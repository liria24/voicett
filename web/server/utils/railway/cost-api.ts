import type {
    CostRange,
    RailwayBillingMeta,
    RailwayCostBreakdownItem,
    RailwayCostSnapshot,
    RailwayDailyCostItem,
    RailwayDeploymentInfo,
    RailwayMetricSeries,
    RailwayVolumeStatus,
} from "../../../shared/types/railway";
import { createTwoTierCache, getEdgeCache } from "../edge-cache";
import { isRecord, readEnvString } from "../env";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";
import {
    buildDailyCostWindowUtc,
    BURN_24H_WINDOW_MS,
    calculateRailwayRunRateBreakdown,
    DAILY_COST_DAYS,
    DEFAULT_CYCLE_DAYS,
    METRIC_MEASUREMENTS,
    parseDailyCostsFromMetrics,
    parseDailyCostsFromRailql,
    parseDeployments,
    parseProjectBillingMeta,
    parseRailwayMetrics,
    parseVolumeInstance,
    ROLLING_RUN_RATE_WINDOW_MS,
    sampleRateForRange,
    USAGE_MEASUREMENTS,
    windowMsForRange,
} from "./cost-calc";
import type { CachedProjectMeta } from "./cost-calc";
import { executeRailwayGraphQL, formatRailwayGraphQLFailure, hasAuthGraphQLError } from "./graphql";

const RAILWAY_CACHE_PREFIX = "/__internal-cache/railway-v8";
const RAILWAY_CACHE_TTL_MS = 120_000;
export const RAILWAY_DEGRADED_CACHE_TTL_MS = 20_000;
const RAILWAY_EMPTY_METRICS_TTL_MS = 60_000;
export const RAILWAY_DAILY_COST_CACHE_TTL_MS = 10 * 60_000;
const MAX_RAILWAY_CACHE_ENTRIES = 64;
const PROJECT_ID_SAFE_RE = /^[A-Za-z0-9_-]{1,64}$/;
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

interface CachedDailyCostsSnapshot {
    fetched_at: string;
    items: RailwayDailyCostItem[];
}

function computeRemainingExpiry(
    fetchedAtIso: string | undefined,
    ttlMs: number,
    nowMs: number,
): number {
    const parsed = fetchedAtIso ? Date.parse(fetchedAtIso) : Number.NaN;
    return Number.isFinite(parsed) ? parsed + ttlMs : nowMs + ttlMs;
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

const metaCache = createTwoTierCache<CachedProjectMeta>({
    prefix: RAILWAY_CACHE_PREFIX,
    namespace: "meta",
    maxEntries: MAX_RAILWAY_CACHE_ENTRIES,
    parseLegacy(raw, nowMs) {
        if (!isRecord(raw) || typeof raw.fetched_at !== "string") {
            return null;
        }
        const value = raw as unknown as CachedProjectMeta;
        return { value, expiresAt: computeMetaExpiry(value, nowMs) };
    },
});

const coreCache = createTwoTierCache<CachedCoreSnapshot>({
    prefix: RAILWAY_CACHE_PREFIX,
    namespace: "core",
    maxEntries: MAX_RAILWAY_CACHE_ENTRIES,
    parseLegacy(raw, nowMs) {
        if (!isRecord(raw) || typeof raw.fetched_at !== "string") {
            return null;
        }
        const value = raw as unknown as CachedCoreSnapshot;
        const ttlMs = value.error ? RAILWAY_DEGRADED_CACHE_TTL_MS : RAILWAY_CACHE_TTL_MS;
        return { value, expiresAt: computeRemainingExpiry(value.fetched_at, ttlMs, nowMs) };
    },
});

const metricsCache = createTwoTierCache<CachedMetricsSnapshot>({
    prefix: RAILWAY_CACHE_PREFIX,
    namespace: "metrics",
    maxEntries: MAX_RAILWAY_CACHE_ENTRIES,
    parseLegacy(raw, nowMs) {
        if (!isRecord(raw) || typeof raw.fetched_at !== "string" || !Array.isArray(raw.metrics)) {
            return null;
        }
        const value = raw as unknown as CachedMetricsSnapshot;
        const ttlMs = value.error
            ? RAILWAY_DEGRADED_CACHE_TTL_MS
            : value.metrics.length > 0
              ? RAILWAY_CACHE_TTL_MS
              : RAILWAY_EMPTY_METRICS_TTL_MS;
        return { value, expiresAt: computeRemainingExpiry(value.fetched_at, ttlMs, nowMs) };
    },
});

const dailyCostCache = createTwoTierCache<CachedDailyCostsSnapshot>({
    prefix: RAILWAY_CACHE_PREFIX,
    namespace: "daily-costs",
    maxEntries: MAX_RAILWAY_CACHE_ENTRIES,
    parseLegacy(raw, nowMs) {
        if (!isRecord(raw) || typeof raw.fetched_at !== "string" || !Array.isArray(raw.items)) {
            return null;
        }
        const value = raw as unknown as CachedDailyCostsSnapshot;
        const ttlMs =
            value.items.length > 0
                ? RAILWAY_DAILY_COST_CACHE_TTL_MS
                : RAILWAY_DEGRADED_CACHE_TTL_MS;
        return { value, expiresAt: computeRemainingExpiry(value.fetched_at, ttlMs, nowMs) };
    },
});

export function resetRailwayCacheForTest(): void {
    metaCache.clear();
    coreCache.clear();
    metricsCache.clear();
    dailyCostCache.clear();
}

const PROJECT_BILLING_META_QUERY = `
query RailwayProjectBillingMeta($projectId: String!) {
  project(id: $projectId) {
    createdAt
    workspace {
      id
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

const RAILQL_DAILY_COST_QUERY = `
query RailwayDailyCost($workspaceId: String!, $query: String!, $startDate: DateTime!, $endDate: DateTime!, $stepSeconds: Int!) {
  railqlQuery(workspaceId: $workspaceId, query: $query, startDate: $startDate, endDate: $endDate, stepSeconds: $stepSeconds) {
    ... on RailqlSeriesResult {
      timestamps
      series {
        labels {
          key
          value
        }
        values
      }
    }
  }
}`;

const PROJECT_DAILY_METRICS_QUERY = `
query RailwayDailyMetricsFallback($projectId: String!, $startDate: DateTime!, $endDate: DateTime!, $sampleRateSeconds: Int!, $averagingWindowSeconds: Int!, $measurements: [MetricMeasurement!]!) {
  metrics(projectId: $projectId, startDate: $startDate, endDate: $endDate, sampleRateSeconds: $sampleRateSeconds, averagingWindowSeconds: $averagingWindowSeconds, includeDeleted: true, measurements: $measurements) {
    measurement
    values {
      ts
      value
    }
  }
}`;

interface RailwayCostContext {
    token: string;
    projectId: string;
    environmentId?: string;
    serviceId?: string;
    volumeId?: string;
    coreKey: string;
    metricsKey: string;
    dailyCostKey: string;
    range: CostRange;
    includeMetrics: boolean;
    includeDailyCosts: boolean;
    refresh: boolean;
    nowMs: number;
    fetchedAt: string;
    fetchImpl: FetchLike;
    edgeCache: Cache | null;
    waitUntil?: (promise: Promise<unknown>) => void;
}

async function loadRailwayMeta(ctx: RailwayCostContext): Promise<CachedProjectMeta | null> {
    if (!ctx.refresh) {
        const hit = await metaCache.read(ctx.edgeCache, ctx.projectId, ctx.nowMs);
        if (hit) {
            return hit;
        }
    }
    const res = await executeRailwayGraphQL(
        ctx.token,
        PROJECT_BILLING_META_QUERY,
        { projectId: ctx.projectId },
        ctx.fetchImpl,
    ).catch(() => null);
    const parsed = parseProjectBillingMeta(res?.data?.project, ctx.fetchedAt);
    if (parsed) {
        metaCache.writeUntil(
            ctx.edgeCache,
            ctx.projectId,
            parsed,
            computeMetaExpiry(parsed, ctx.nowMs),
            ctx.nowMs,
            ctx.waitUntil,
        );
    }
    return parsed;
}

async function loadRailwayCore(
    ctx: RailwayCostContext,
    cachedCore: CachedCoreSnapshot | null,
    metaPromise: Promise<CachedProjectMeta | null>,
): Promise<CachedCoreSnapshot> {
    if (cachedCore) {
        return cachedCore;
    }
    const recentStartDate = new Date(ctx.nowMs - ROLLING_RUN_RATE_WINDOW_MS).toISOString();
    const recent24hStartDate = new Date(ctx.nowMs - BURN_24H_WINDOW_MS).toISOString();
    const { query, variables } = buildConsolidatedCoreQuery({
        projectId: ctx.projectId,
        recentStartDate,
        recent24hStartDate,
        environmentId: ctx.environmentId,
        serviceId: ctx.serviceId,
        volumeId: ctx.volumeId,
    });
    const coreErrors: string[] = [];
    const [res, meta] = await Promise.all([
        executeRailwayGraphQL(ctx.token, query, variables, ctx.fetchImpl).catch((err: unknown) => {
            console.warn("[railway-client] core GraphQL request failed", err);
            coreErrors.push(formatRailwayGraphQLFailure(err, "Railway billing query failed."));
            return null;
        }),
        metaPromise,
    ]);
    if (res?.errors && res.errors.length > 0) {
        console.warn("[railway-client] core GraphQL errors", res.errors);
        coreErrors.push(
            hasAuthGraphQLError(res.errors) ? "Not Authorized" : "Railway API returned an error.",
        );
    }
    const parsedCost = calculateRailwayRunRateBreakdown({
        recentUsageRaw: res?.data?.recentUsage,
        recent24hUsageRaw: res?.data?.recent24hUsage,
        cycleUsageRaw: res?.data?.usage,
        nowMs: ctx.nowMs,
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
        fetched_at: ctx.fetchedAt,
        available: coreAvailable,
        error: coreErrors[0],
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
        coreCache.write(ctx.edgeCache, ctx.coreKey, result, coreTtlMs, ctx.nowMs, ctx.waitUntil);
    }
    return result;
}

async function loadRailwayMetrics(
    ctx: RailwayCostContext,
    cachedMetrics: CachedMetricsSnapshot | null,
): Promise<CachedMetricsSnapshot> {
    if (!ctx.includeMetrics) {
        return { fetched_at: ctx.fetchedAt, metrics: [] };
    }
    if (cachedMetrics) {
        return cachedMetrics;
    }
    const metricStart = new Date(ctx.nowMs - windowMsForRange(ctx.range)).toISOString();
    const metricsErrors: string[] = [];
    const metricsRes = ctx.environmentId
        ? await executeRailwayGraphQL(
              ctx.token,
              METRICS_QUERY,
              {
                  environmentId: ctx.environmentId,
                  serviceId: ctx.serviceId,
                  startDate: metricStart,
                  sampleRateSeconds: sampleRateForRange(ctx.range),
                  measurements: [...METRIC_MEASUREMENTS],
              },
              ctx.fetchImpl,
          ).catch((err: unknown) => {
              console.warn("[railway-client] metrics GraphQL request failed", err);
              metricsErrors.push(
                  formatRailwayGraphQLFailure(
                      err,
                      "Railway metrics query failed.",
                      "Railway metrics",
                  ),
              );
              return null;
          })
        : null;
    if (metricsRes?.errors && metricsRes.errors.length > 0) {
        console.warn("[railway-client] metrics GraphQL errors", metricsRes.errors);
        metricsErrors.push(
            hasAuthGraphQLError(metricsRes.errors)
                ? "Not Authorized"
                : "Railway metrics API returned an error.",
        );
    }
    const metrics = parseRailwayMetrics(metricsRes?.data?.metrics);
    const result: CachedMetricsSnapshot = {
        fetched_at: ctx.fetchedAt,
        metrics,
        error: metricsErrors[0],
    };
    if (metrics.length > 0 || !ctx.environmentId || metricsErrors.length === 0) {
        const ttlMs =
            metricsErrors.length > 0
                ? RAILWAY_DEGRADED_CACHE_TTL_MS
                : metrics.length > 0 || !ctx.environmentId
                  ? RAILWAY_CACHE_TTL_MS
                  : RAILWAY_EMPTY_METRICS_TTL_MS;
        metricsCache.write(ctx.edgeCache, ctx.metricsKey, result, ttlMs, ctx.nowMs, ctx.waitUntil);
    }
    return result;
}

async function loadRailwayDailyCosts(
    ctx: RailwayCostContext,
    cachedDaily: CachedDailyCostsSnapshot | null,
    metaPromise: Promise<CachedProjectMeta | null>,
): Promise<CachedDailyCostsSnapshot | null> {
    if (!ctx.includeDailyCosts) {
        return null;
    }
    if (cachedDaily) {
        return cachedDaily;
    }
    const window = buildDailyCostWindowUtc(ctx.nowMs, DAILY_COST_DAYS);
    let items: RailwayDailyCostItem[] = [];

    const meta = await metaPromise;
    const workspaceId = meta?.workspace_id ?? null;
    if (workspaceId && PROJECT_ID_SAFE_RE.test(ctx.projectId)) {
        const railqlRes = await executeRailwayGraphQL(
            ctx.token,
            RAILQL_DAILY_COST_QUERY,
            {
                workspaceId,
                query: `metric railway.cost{project=${ctx.projectId}} | sum by resource`,
                startDate: window.startIso,
                endDate: window.endIso,
                stepSeconds: 86_400,
            },
            ctx.fetchImpl,
        ).catch((err: unknown) => {
            console.warn("[railway-client] RailQL daily cost query failed", err);
            return null;
        });
        if (!railqlRes?.errors?.length) {
            items = parseDailyCostsFromRailql(railqlRes?.data?.railqlQuery, window.dayKeys);
        }
    }

    if (items.length === 0) {
        const fallbackRes = await executeRailwayGraphQL(
            ctx.token,
            PROJECT_DAILY_METRICS_QUERY,
            {
                projectId: ctx.projectId,
                startDate: window.startIso,
                endDate: window.endIso,
                sampleRateSeconds: 86_400,
                averagingWindowSeconds: 86_400,
                measurements: [...USAGE_MEASUREMENTS],
            },
            ctx.fetchImpl,
        ).catch((err: unknown) => {
            console.warn("[railway-client] daily cost metrics fallback failed", err);
            return null;
        });
        if (!fallbackRes?.errors?.length) {
            items = parseDailyCostsFromMetrics(
                fallbackRes?.data?.metrics,
                window.dayKeys,
                ctx.nowMs,
            );
        }
    }

    const result: CachedDailyCostsSnapshot = {
        fetched_at: ctx.fetchedAt,
        items,
    };
    const ttlMs =
        items.length > 0 ? RAILWAY_DAILY_COST_CACHE_TTL_MS : RAILWAY_DEGRADED_CACHE_TTL_MS;
    dailyCostCache.write(ctx.edgeCache, ctx.dailyCostKey, result, ttlMs, ctx.nowMs, ctx.waitUntil);
    return result;
}

function assembleRailwayCostSnapshot(
    range: CostRange,
    includeMetrics: boolean,
    core: CachedCoreSnapshot,
    metricsSnap: CachedMetricsSnapshot | null,
    dailyCostsSnap: CachedDailyCostsSnapshot | null,
    cached: boolean,
    fallbackFetchedAt: string,
): RailwayCostSnapshot {
    const metricsList = includeMetrics ? (metricsSnap?.metrics ?? []) : [];
    return {
        configured: true,
        available: core.available || metricsList.length > 0,
        fetched_at: cached
            ? (includeMetrics ? metricsSnap?.fetched_at : undefined) || core.fetched_at
            : fallbackFetchedAt,
        cached,
        error: core.error ?? (includeMetrics ? metricsSnap?.error : undefined),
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
        metrics: metricsList,
        ...(dailyCostsSnap ? { daily_costs: dailyCostsSnap.items } : {}),
        volume: core.volume,
        latest_deployment: core.latest_deployment,
        deployments: core.deployments ?? (core.latest_deployment ? [core.latest_deployment] : []),
    };
}

export async function fetchRailwayCostSnapshot(
    env: EnvRecord,
    options?: {
        range?: CostRange;
        includeMetrics?: boolean;
        includeDailyCosts?: boolean;
        refresh?: boolean;
        nowMs?: number;
        fetchImpl?: FetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<RailwayCostSnapshot> {
    const range = options?.range ?? "24h";
    const includeMetrics = options?.includeMetrics !== false;
    const includeDailyCosts = options?.includeDailyCosts === true;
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
            ...(includeDailyCosts ? { daily_costs: [] } : {}),
            volume: null,
            latest_deployment: null,
            deployments: [],
        };
    }

    const coreKey = `${projectId}:${environmentId ?? ""}:${serviceId ?? ""}:${volumeId ?? ""}`;
    const metricsKey = `${coreKey}:${range}`;
    const dailyCostKey = `${projectId}:${DAILY_COST_DAYS}d`;
    const edgeCache = options?.fetchImpl ? null : getEdgeCache();

    let cachedCore: CachedCoreSnapshot | null = null;
    let cachedMetrics: CachedMetricsSnapshot | null = null;
    let cachedDaily: CachedDailyCostsSnapshot | null = null;
    if (!options?.refresh) {
        [cachedCore, cachedMetrics, cachedDaily] = await Promise.all([
            coreCache.read(edgeCache, coreKey, nowMs),
            includeMetrics
                ? metricsCache.read(edgeCache, metricsKey, nowMs)
                : Promise.resolve(null),
            includeDailyCosts
                ? dailyCostCache.read(edgeCache, dailyCostKey, nowMs)
                : Promise.resolve(null),
        ]);
        if (
            cachedCore &&
            (!includeMetrics || cachedMetrics) &&
            (!includeDailyCosts || cachedDaily)
        ) {
            return assembleRailwayCostSnapshot(
                range,
                includeMetrics,
                cachedCore,
                cachedMetrics,
                cachedDaily,
                true,
                fetchedAt,
            );
        }
    }

    const ctx: RailwayCostContext = {
        token,
        projectId,
        environmentId,
        serviceId,
        volumeId,
        coreKey,
        metricsKey,
        dailyCostKey,
        range,
        includeMetrics,
        includeDailyCosts,
        refresh: options?.refresh === true,
        nowMs,
        fetchedAt,
        fetchImpl: options?.fetchImpl ?? fetch,
        edgeCache,
        waitUntil: options?.waitUntil,
    };

    const needMeta = !cachedCore || (includeDailyCosts && !cachedDaily);
    const metaPromise = needMeta ? loadRailwayMeta(ctx) : Promise.resolve(null);

    const [core, metricsSnap, dailyCostsSnap] = await Promise.all([
        loadRailwayCore(ctx, cachedCore, metaPromise),
        loadRailwayMetrics(ctx, cachedMetrics),
        loadRailwayDailyCosts(ctx, cachedDaily, metaPromise),
    ]);

    return assembleRailwayCostSnapshot(
        range,
        includeMetrics,
        core,
        metricsSnap,
        dailyCostsSnap,
        false,
        fetchedAt,
    );
}
