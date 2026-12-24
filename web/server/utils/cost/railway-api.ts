import type {
    CostRange,
    RailwayBillingMeta,
    RailwayCostBreakdownItem,
    RailwayCostSnapshot,
    RailwayDeploymentInfo,
    RailwayMetricSeries,
    RailwayVolumeStatus,
} from "../../../shared/types/railway";
import {
    edgeCacheRequest,
    getEdgeCache,
    setBoundedMapEntry,
    writeEdgeJsonCache,
} from "../edge-cache";
import { isRecord, readEnvString } from "../env";
import type { EnvRecord } from "../env";
import { fetchJsonWithTimeout } from "../http-client";
import type { FetchLike } from "../voicett/transport";
import {
    BURN_24H_WINDOW_MS,
    calculateRailwayRunRateBreakdown,
    DEFAULT_CYCLE_DAYS,
    METRIC_MEASUREMENTS,
    parseDeployments,
    parseProjectBillingMeta,
    parseRailwayMetrics,
    parseVolumeInstance,
    ROLLING_RUN_RATE_WINDOW_MS,
    sampleRateForRange,
    USAGE_MEASUREMENTS,
    windowMsForRange,
} from "./railway-calc";
import type { CachedProjectMeta } from "./railway-calc";

const RAILWAY_GRAPHQL_ENDPOINT = "https://backboard.railway.com/graphql/v2";
const RAILWAY_CACHE_PREFIX = "/__internal-cache/railway-v7";
const RAILWAY_TIMEOUT_MS = 8000;
const RAILWAY_CACHE_TTL_MS = 120_000;
export const RAILWAY_DEGRADED_CACHE_TTL_MS = 20_000;
const RAILWAY_EMPTY_METRICS_TTL_MS = 60_000;
const MAX_RAILWAY_CACHE_ENTRIES = 64;
// Plan & billing cycle metadata rarely changes, so cache for 6 hours (auto-invalidated on cycle rollover).
export const RAILWAY_META_CACHE_TTL_MS = 6 * 60 * 60 * 1000;

interface CachedCoreSnapshot {
    fetched_at: string;
    available: boolean;
    error?: string;
    base_plan_usd: number;
    metered_monthly_usd: number;
    metered_cycle_usd: number;
    overage_monthly_usd: number;
    overage_cycle_usd: number;
    estimated_monthly_usd: number;
    current_cycle_usd: number;
    billing: RailwayBillingMeta;
    breakdown: RailwayCostBreakdownItem[];
    volume: RailwayVolumeStatus | null;
    latest_deployment: RailwayDeploymentInfo | null;
    deployments: RailwayDeploymentInfo[];
}

interface CachedMetricsSnapshot {
    fetched_at: string;
    metrics: RailwayMetricSeries[];
    error?: string;
}

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

const metaMemoryCache = new Map<string, MemoryCacheEntry<CachedProjectMeta>>();
const coreMemoryCache = new Map<string, MemoryCacheEntry<CachedCoreSnapshot>>();
const metricsMemoryCache = new Map<string, MemoryCacheEntry<CachedMetricsSnapshot>>();

function railwayEdgeRequest(namespace: string, cacheKey: string): Request {
    return edgeCacheRequest(RAILWAY_CACHE_PREFIX, namespace, cacheKey);
}

function setBoundedRailwayCache<T>(
    map: Map<string, MemoryCacheEntry<T>>,
    key: string,
    entry: MemoryCacheEntry<T>,
    nowMs: number,
): void {
    setBoundedMapEntry(map, key, entry, MAX_RAILWAY_CACHE_ENTRIES, {
        nowMs,
        getExpiresAt: (v) => v.expiresAt,
    });
}

function computeRemainingExpiry(
    fetchedAtIso: string | undefined,
    ttlMs: number,
    nowMs: number,
): number {
    if (!fetchedAtIso) {
        return nowMs + ttlMs;
    }
    const parsed = Date.parse(fetchedAtIso);
    if (!Number.isFinite(parsed)) {
        return nowMs + ttlMs;
    }
    return parsed + ttlMs;
}

function computeMetaExpiry(meta: CachedProjectMeta, nowMs: number): number {
    const ttlExpiry = computeRemainingExpiry(meta.fetched_at, RAILWAY_META_CACHE_TTL_MS, nowMs);
    if (meta.cycle_end) {
        const cycleEndMs = Date.parse(meta.cycle_end);
        // Auto-expire shortly after billing cycle rollover so new cycle boundaries apply promptly.
        if (Number.isFinite(cycleEndMs)) {
            return Math.min(ttlExpiry, cycleEndMs + 60_000);
        }
    }
    return ttlExpiry;
}

async function readCache<T extends { fetched_at: string }>(
    memMap: Map<string, MemoryCacheEntry<T>>,
    edgeCache: Cache | null,
    namespace: string,
    cacheKey: string,
    nowMs: number,
    computeExpiry: (value: T) => number = (v) =>
        computeRemainingExpiry(v.fetched_at, RAILWAY_CACHE_TTL_MS, nowMs),
): Promise<T | null> {
    const hit = memMap.get(cacheKey);
    if (hit && hit.expiresAt > nowMs) {
        return hit.value;
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(railwayEdgeRequest(namespace, cacheKey));
            if (cachedRes) {
                const raw: unknown = await cachedRes.json();
                const parsed = raw as T;
                const expiresAt = computeExpiry(parsed);
                if (expiresAt > nowMs) {
                    setBoundedRailwayCache(memMap, cacheKey, { value: parsed, expiresAt }, nowMs);
                    return parsed;
                }
            }
        } catch {
            // Fall through to live fetch on edge cache read errors.
        }
    }
    return null;
}

function writeCache<T>(
    memMap: Map<string, MemoryCacheEntry<T>>,
    edgeCache: Cache | null,
    namespace: string,
    cacheKey: string,
    value: T,
    expiresAt: number,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    setBoundedRailwayCache(memMap, cacheKey, { value, expiresAt }, nowMs);
    const maxAgeSeconds = Math.max(1, Math.floor((expiresAt - nowMs) / 1000));
    writeEdgeJsonCache(
        edgeCache,
        railwayEdgeRequest(namespace, cacheKey),
        value,
        maxAgeSeconds,
        waitUntilFn,
    );
}

export function resetRailwayCacheForTest(): void {
    metaMemoryCache.clear();
    coreMemoryCache.clear();
    metricsMemoryCache.clear();
}

interface GraphQLResult {
    data?: Record<string, unknown>;
    errors?: Array<{ message?: string }>;
}

async function executeRailwayGraphQL(
    token: string,
    query: string,
    variables: Record<string, unknown>,
    fetchImpl: FetchLike,
): Promise<GraphQLResult> {
    const res = await fetchJsonWithTimeout(
        fetchImpl,
        RAILWAY_GRAPHQL_ENDPOINT,
        {
            method: "POST",
            headers: {
                "Content-Type": "application/json",
                Accept: "application/json",
                Authorization: `Bearer ${token}`,
            },
            body: JSON.stringify({ query, variables }),
        },
        RAILWAY_TIMEOUT_MS,
    );
    if (!res.ok) {
        throw new Error(`Railway GraphQL HTTP ${res.status}`);
    }
    const raw = res.data;
    if (!isRecord(raw)) {
        throw new Error("Railway GraphQL returned non-object response");
    }
    const result: GraphQLResult = {};
    if (isRecord(raw.data)) {
        result.data = raw.data;
    }
    if (Array.isArray(raw.errors)) {
        result.errors = raw.errors
            .filter((item): item is Record<string, unknown> => isRecord(item))
            .map((item) => ({
                message: typeof item.message === "string" ? item.message : "unknown graphql error",
            }));
    }
    return result;
}

const PROJECT_BILLING_META_QUERY = `
query RailwayProjectBillingMeta($projectId: String!) {
  project(id: $projectId) {
    createdAt
    workspace {
      plan
      subscriptionPlanLimit
      customer {
        billingPeriod {
          start
          end
        }
      }
    }
  }
}`;

function buildConsolidatedCoreQuery(params: {
    projectId: string;
    recentStartDate: string;
    recent24hStartDate: string;
    environmentId?: string;
    serviceId?: string;
    volumeId?: string;
}): { query: string; variables: Record<string, unknown> } {
    const varDecls = [
        "$projectId: String!",
        "$recentStartDate: DateTime!",
        "$recent24hStartDate: DateTime!",
        "$measurements: [MetricMeasurement!]!",
    ];
    const fields = [
        `  recentUsage: usage(projectId: $projectId, startDate: $recentStartDate, measurements: $measurements) {
    measurement
    value
  }`,
        `  recent24hUsage: usage(projectId: $projectId, startDate: $recent24hStartDate, measurements: $measurements) {
    measurement
    value
  }`,
        `  usage(projectId: $projectId, measurements: $measurements) {
    measurement
    value
  }`,
    ];
    const variables: Record<string, unknown> = {
        projectId: params.projectId,
        recentStartDate: params.recentStartDate,
        recent24hStartDate: params.recent24hStartDate,
        measurements: [...USAGE_MEASUREMENTS],
    };

    if (params.volumeId) {
        varDecls.push("$volumeId: String!");
        fields.push(`  volumeInstance(id: $volumeId) {
    id
    currentSizeMB
    sizeMB
  }`);
        variables.volumeId = params.volumeId;
    }

    if (params.environmentId && params.serviceId) {
        varDecls.push("$environmentId: String!", "$serviceId: String!");
        fields.push(`  deployments(first: 50, input: { projectId: $projectId, environmentId: $environmentId, serviceId: $serviceId }) {
    edges {
      node {
        id
        status
        createdAt
      }
    }
  }`);
        variables.environmentId = params.environmentId;
        variables.serviceId = params.serviceId;
    }

    const query = `query RailwayCoreSnapshot(${varDecls.join(", ")}) {\n${fields.join("\n")}\n}`;
    return { query, variables };
}

const METRICS_QUERY = `
query ServiceMetrics($environmentId: String!, $serviceId: String, $startDate: DateTime!, $sampleRateSeconds: Int, $measurements: [MetricMeasurement!]!) {
  metrics(environmentId: $environmentId, serviceId: $serviceId, startDate: $startDate, sampleRateSeconds: $sampleRateSeconds, measurements: $measurements) {
    measurement
    values {
      ts
      value
    }
  }
}`;

export async function fetchRailwayCostSnapshot(
    env: EnvRecord,
    options?: {
        range?: CostRange;
        includeMetrics?: boolean;
        refresh?: boolean;
        nowMs?: number;
        fetchImpl?: FetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<RailwayCostSnapshot> {
    const range = options?.range ?? "24h";
    const includeMetrics = options?.includeMetrics !== false;
    const nowMs = options?.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();

    const token = readEnvString(env, "RAILWAY_API_TOKEN");
    const projectId = readEnvString(env, "RAILWAY_PROJECT_ID");
    const environmentId = readEnvString(env, "RAILWAY_ENVIRONMENT_ID");
    const serviceId = readEnvString(env, "RAILWAY_SERVICE_ID");
    const volumeId = readEnvString(env, "RAILWAY_VOLUME_ID");

    if (!token || !projectId) {
        return {
            configured: false,
            available: false,
            fetched_at: fetchedAt,
            cached: false,
            error: "RAILWAY_API_TOKEN and RAILWAY_PROJECT_ID are not configured.",
            range,
            base_plan_usd: 0,
            metered_monthly_usd: 0,
            metered_cycle_usd: 0,
            overage_monthly_usd: 0,
            overage_cycle_usd: 0,
            estimated_monthly_usd: 0,
            current_cycle_usd: 0,
            breakdown: [],
            metrics: [],
            volume: null,
            latest_deployment: null,
            deployments: [],
        };
    }

    const coreKey = `${projectId}:${environmentId ?? ""}:${serviceId ?? ""}:${volumeId ?? ""}`;
    const metricsKey = `${coreKey}:${range}`;
    const edgeCache = options?.fetchImpl ? null : getEdgeCache();

    let cachedCore: CachedCoreSnapshot | null = null;
    let cachedMetrics: CachedMetricsSnapshot | null = null;
    if (!options?.refresh) {
        [cachedCore, cachedMetrics] = await Promise.all([
            readCache(coreMemoryCache, edgeCache, "core", coreKey, nowMs, (val) =>
                computeRemainingExpiry(
                    val.fetched_at,
                    val.error ? RAILWAY_DEGRADED_CACHE_TTL_MS : RAILWAY_CACHE_TTL_MS,
                    nowMs,
                ),
            ),
            includeMetrics
                ? readCache(metricsMemoryCache, edgeCache, "metrics", metricsKey, nowMs, (val) =>
                      computeRemainingExpiry(
                          val.fetched_at,
                          val.error
                              ? RAILWAY_DEGRADED_CACHE_TTL_MS
                              : val.metrics.length > 0
                                ? RAILWAY_CACHE_TTL_MS
                                : RAILWAY_EMPTY_METRICS_TTL_MS,
                          nowMs,
                      ),
                  )
                : Promise.resolve(null),
        ]);
        if (cachedCore && (!includeMetrics || cachedMetrics)) {
            const metricsList = includeMetrics ? (cachedMetrics?.metrics ?? []) : [];
            return {
                configured: true,
                available: cachedCore.available || metricsList.length > 0,
                fetched_at:
                    (includeMetrics ? cachedMetrics?.fetched_at : undefined) ||
                    cachedCore.fetched_at,
                cached: true,
                error: cachedCore.error ?? (includeMetrics ? cachedMetrics?.error : undefined),
                range,
                base_plan_usd: cachedCore.base_plan_usd,
                metered_monthly_usd: cachedCore.metered_monthly_usd,
                metered_cycle_usd: cachedCore.metered_cycle_usd,
                overage_monthly_usd: cachedCore.overage_monthly_usd,
                overage_cycle_usd: cachedCore.overage_cycle_usd,
                estimated_monthly_usd: cachedCore.estimated_monthly_usd,
                current_cycle_usd: cachedCore.current_cycle_usd,
                billing: cachedCore.billing,
                breakdown: cachedCore.breakdown,
                metrics: metricsList,
                volume: cachedCore.volume,
                latest_deployment: cachedCore.latest_deployment,
                deployments:
                    cachedCore.deployments ??
                    (cachedCore.latest_deployment ? [cachedCore.latest_deployment] : []),
            };
        }
    }

    const fetchImpl = options?.fetchImpl ?? fetch;

    const loadMeta = async (): Promise<CachedProjectMeta | null> => {
        if (!options?.refresh) {
            const hit = await readCache(
                metaMemoryCache,
                edgeCache,
                "meta",
                projectId,
                nowMs,
                (val) => computeMetaExpiry(val, nowMs),
            );
            if (hit) {
                return hit;
            }
        }

        const res = await executeRailwayGraphQL(
            token,
            PROJECT_BILLING_META_QUERY,
            { projectId },
            fetchImpl,
        ).catch(() => null);
        const parsed = parseProjectBillingMeta(res?.data?.project, fetchedAt);
        if (parsed) {
            const expiresAt = computeMetaExpiry(parsed, nowMs);
            writeCache(
                metaMemoryCache,
                edgeCache,
                "meta",
                projectId,
                parsed,
                expiresAt,
                nowMs,
                options?.waitUntil,
            );
        }
        return parsed;
    };

    const loadCore = async (): Promise<CachedCoreSnapshot> => {
        if (cachedCore) {
            return cachedCore;
        }
        const recentStartDate = new Date(nowMs - ROLLING_RUN_RATE_WINDOW_MS).toISOString();
        const recent24hStartDate = new Date(nowMs - BURN_24H_WINDOW_MS).toISOString();
        const { query, variables } = buildConsolidatedCoreQuery({
            projectId,
            recentStartDate,
            recent24hStartDate,
            environmentId,
            serviceId,
            volumeId,
        });
        const coreErrors: string[] = [];
        const [res, meta] = await Promise.all([
            executeRailwayGraphQL(token, query, variables, fetchImpl).catch((err: unknown) => {
                console.warn("[railway-client] core GraphQL request failed", err);
                const httpMatch =
                    err instanceof Error ? /^Railway GraphQL HTTP (\d+)$/.exec(err.message) : null;
                coreErrors.push(
                    httpMatch
                        ? `Railway API returned HTTP ${httpMatch[1]}.`
                        : "Railway billing query failed.",
                );
                return null;
            }),
            loadMeta(),
        ]);
        if (res?.errors && res.errors.length > 0) {
            console.warn("[railway-client] core GraphQL errors", res.errors);
            const hasAuthErr = res.errors.some(
                (e) =>
                    typeof e.message === "string" &&
                    /\b(?:not authorized|unauthorized|forbidden)\b/i.test(e.message),
            );
            coreErrors.push(hasAuthErr ? "Not Authorized" : "Railway API returned an error.");
        }
        const parsedCost = calculateRailwayRunRateBreakdown({
            recentUsageRaw: res?.data?.recentUsage,
            recent24hUsageRaw: res?.data?.recent24hUsage,
            cycleUsageRaw: res?.data?.usage,
            nowMs,
            meta,
        });
        const volume = parseVolumeInstance(res?.data?.volumeInstance);
        const deployments = parseDeployments(res?.data?.deployments);
        const latestDeployment = deployments[0] ?? null;
        const coreAvailable = Boolean(
            res?.data?.recentUsage || res?.data?.usage || volume || latestDeployment,
        );
        const billing: RailwayBillingMeta = {
            plan: meta?.plan ?? null,
            base_plan_usd: parsedCost.basePlanUsd,
            included_credit_usd: meta?.included_credit_usd ?? null,
            cycle_start: meta?.cycle_start ?? null,
            cycle_end: meta?.cycle_end ?? null,
            cycle_days: meta?.cycle_days ?? DEFAULT_CYCLE_DAYS,
            project_created_at: meta?.project_created_at ?? null,
            observed_hours: parsedCost.observedHours,
            cycle_forecast_usd: parsedCost.cycleForecastUsd,
            metered_cycle_forecast_usd: parsedCost.meteredCycleForecastUsd,
            ...(parsedCost.metered24hUsd !== undefined
                ? { metered_24h_usd: parsedCost.metered24hUsd }
                : {}),
            ...(parsedCost.dailyBurn24hUsd !== undefined
                ? { daily_burn_24h_usd: parsedCost.dailyBurn24hUsd }
                : {}),
            daily_burn_7d_usd: parsedCost.dailyBurn7dUsd,
            ...(parsedCost.observed24hHours !== undefined
                ? { observed_24h_hours: parsedCost.observed24hHours }
                : {}),
        };
        const result: CachedCoreSnapshot = {
            fetched_at: fetchedAt,
            available: coreAvailable,
            error: coreErrors.length > 0 ? coreErrors[0] : undefined,
            base_plan_usd: parsedCost.basePlanUsd,
            metered_monthly_usd: parsedCost.meteredMonthlyUsd,
            metered_cycle_usd: parsedCost.meteredCycleUsd,
            overage_monthly_usd: parsedCost.overageMonthlyUsd,
            overage_cycle_usd: parsedCost.overageCycleUsd,
            estimated_monthly_usd: parsedCost.estimatedMonthlyUsd,
            current_cycle_usd: parsedCost.currentCycleUsd,
            billing,
            breakdown: parsedCost.breakdown,
            volume,
            latest_deployment: latestDeployment,
            deployments,
        };
        if (coreAvailable) {
            const coreTtlMs = result.error ? RAILWAY_DEGRADED_CACHE_TTL_MS : RAILWAY_CACHE_TTL_MS;
            writeCache(
                coreMemoryCache,
                edgeCache,
                "core",
                coreKey,
                result,
                nowMs + coreTtlMs,
                nowMs,
                options?.waitUntil,
            );
        }
        return result;
    };

    const loadMetrics = async (): Promise<CachedMetricsSnapshot> => {
        if (!includeMetrics) {
            return { fetched_at: fetchedAt, metrics: [] };
        }
        if (cachedMetrics) {
            return cachedMetrics;
        }
        const metricWindowMs = windowMsForRange(range);
        const metricStart = new Date(nowMs - metricWindowMs).toISOString();
        const sampleRateSeconds = sampleRateForRange(range);

        const metricsErrors: string[] = [];
        const metricsRes = environmentId
            ? await executeRailwayGraphQL(
                  token,
                  METRICS_QUERY,
                  {
                      environmentId,
                      serviceId,
                      startDate: metricStart,
                      sampleRateSeconds,
                      measurements: [...METRIC_MEASUREMENTS],
                  },
                  fetchImpl,
              ).catch((err: unknown) => {
                  console.warn("[railway-client] metrics GraphQL request failed", err);
                  const httpMatch =
                      err instanceof Error
                          ? /^Railway GraphQL HTTP (\d+)$/.exec(err.message)
                          : null;
                  metricsErrors.push(
                      httpMatch
                          ? `Railway metrics returned HTTP ${httpMatch[1]}.`
                          : "Railway metrics query failed.",
                  );
                  return null;
              })
            : null;
        if (metricsRes?.errors && metricsRes.errors.length > 0) {
            console.warn("[railway-client] metrics GraphQL errors", metricsRes.errors);
            const hasAuthErr = metricsRes.errors.some(
                (e) =>
                    typeof e.message === "string" &&
                    /\b(?:not authorized|unauthorized|forbidden)\b/i.test(e.message),
            );
            metricsErrors.push(
                hasAuthErr ? "Not Authorized" : "Railway metrics API returned an error.",
            );
        }
        const metrics = parseRailwayMetrics(metricsRes?.data?.metrics);
        const result: CachedMetricsSnapshot = {
            fetched_at: fetchedAt,
            metrics,
            error: metricsErrors.length > 0 ? metricsErrors[0] : undefined,
        };
        if (metrics.length > 0 || !environmentId || metricsErrors.length === 0) {
            const ttlMs =
                metricsErrors.length > 0
                    ? RAILWAY_DEGRADED_CACHE_TTL_MS
                    : metrics.length > 0 || !environmentId
                      ? RAILWAY_CACHE_TTL_MS
                      : RAILWAY_EMPTY_METRICS_TTL_MS;
            writeCache(
                metricsMemoryCache,
                edgeCache,
                "metrics",
                metricsKey,
                result,
                nowMs + ttlMs,
                nowMs,
                options?.waitUntil,
            );
        }
        return result;
    };

    const [core, metricsSnap] = await Promise.all([loadCore(), loadMetrics()]);

    return {
        configured: true,
        available: core.available || metricsSnap.metrics.length > 0,
        fetched_at: fetchedAt,
        cached: false,
        error: core.error ?? metricsSnap.error,
        range,
        base_plan_usd: core.base_plan_usd,
        metered_monthly_usd: core.metered_monthly_usd,
        metered_cycle_usd: core.metered_cycle_usd,
        overage_monthly_usd: core.overage_monthly_usd,
        overage_cycle_usd: core.overage_cycle_usd,
        estimated_monthly_usd: core.estimated_monthly_usd,
        current_cycle_usd: core.current_cycle_usd,
        billing: core.billing,
        breakdown: core.breakdown,
        metrics: metricsSnap.metrics,
        volume: core.volume,
        latest_deployment: core.latest_deployment,
        deployments: core.deployments,
    };
}
