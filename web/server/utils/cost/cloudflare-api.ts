import type {
    CloudflareBillingWindow,
    CloudflareCostSnapshot,
    CloudflareD1Stats,
    CloudflareDeploymentInfo,
    CloudflareMetricPoint,
    CloudflareWorkerSummary,
} from "../../../shared/types/cloudflare";
import type { CostRange } from "../../../shared/types/railway";
import { DEFAULT_D1_DATABASE_ID } from "../d1";
import {
    edgeCacheRequest,
    getEdgeCache,
    setBoundedMapEntry,
    touchLruMapEntry,
    writeEdgeJsonCache,
} from "../edge-cache";
import { isRecord, readEnvString } from "../env";
import type { EnvRecord } from "../env";
import { fetchJsonWithTimeout } from "../http-client";
import type { FetchLike } from "../voicett/transport";
import {
    calculateCloudflareCostBreakdown,
    cloudflareRangeSpec,
    DAY_MS,
    extractFirstAccount,
    monthWindowUtc,
    parseCloudflareAccountCore,
    parseCloudflareWorkersSeries,
    parseDeploymentsPayload,
    resolvePlan,
} from "./cloudflare-calc";
import type { CloudflareRangeSpec } from "./cloudflare-calc";

const CLOUDFLARE_GRAPHQL_ENDPOINT = "https://api.cloudflare.com/client/v4/graphql";
const CLOUDFLARE_API_BASE = "https://api.cloudflare.com/client/v4";
const CLOUDFLARE_CACHE_PREFIX = "/__internal-cache/cloudflare-cost-v4";
const DEFAULT_SCRIPT_NAME = "voicett-web";
const CLOUDFLARE_TIMEOUT_MS = 8_000;
const CLOUDFLARE_CACHE_TTL_MS = 120_000;
export const CLOUDFLARE_DEGRADED_CACHE_TTL_MS = 20_000;
const MAX_CACHE_ENTRIES = 32;

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

interface CachedCloudflareCore {
    fetched_at: string;
    available: boolean;
    error?: string;
    worker_summary: CloudflareWorkerSummary | null;
    d1: CloudflareD1Stats | null;
    deployments: CloudflareDeploymentInfo[];
    latest_deployment: CloudflareDeploymentInfo | null;
}

interface CachedCloudflareSeries {
    fetched_at: string;
    metrics: CloudflareMetricPoint[];
    error?: string;
}

const coreMemoryCache = new Map<string, MemoryCacheEntry<CachedCloudflareCore>>();
const seriesMemoryCache = new Map<string, MemoryCacheEntry<CachedCloudflareSeries>>();

function cfEdgeRequest(namespace: "core" | "series", cacheKey: string): Request {
    return edgeCacheRequest(CLOUDFLARE_CACHE_PREFIX, namespace, cacheKey);
}

function setBoundedCache<T>(
    map: Map<string, MemoryCacheEntry<T>>,
    key: string,
    entry: MemoryCacheEntry<T>,
    nowMs: number,
): void {
    setBoundedMapEntry(map, key, entry, MAX_CACHE_ENTRIES, {
        nowMs,
        getExpiresAt: (v) => v.expiresAt,
    });
}

async function readCloudflareCache<T>(
    map: Map<string, MemoryCacheEntry<T>>,
    edgeCache: Cache | null,
    namespace: "core" | "series",
    cacheKey: string,
    nowMs: number,
): Promise<T | null> {
    const mem = map.get(cacheKey);
    if (mem) {
        if (mem.expiresAt > nowMs) {
            touchLruMapEntry(map, cacheKey, mem);
            return mem.value;
        }
        map.delete(cacheKey);
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(cfEdgeRequest(namespace, cacheKey));
            if (cachedRes) {
                const raw: unknown = await cachedRes.json();
                if (
                    isRecord(raw) &&
                    "value" in raw &&
                    typeof raw.expiresAt === "number" &&
                    raw.expiresAt > nowMs
                ) {
                    const value = raw.value as T;
                    setBoundedCache(map, cacheKey, { value, expiresAt: raw.expiresAt }, nowMs);
                    return value;
                }
            }
        } catch {
            // Fall through to live fetch.
        }
    }
    return null;
}

function writeCloudflareCache<T>(
    map: Map<string, MemoryCacheEntry<T>>,
    edgeCache: Cache | null,
    namespace: "core" | "series",
    cacheKey: string,
    value: T,
    ttlMs: number,
    nowMs: number,
    waitUntil?: (promise: Promise<unknown>) => void,
): void {
    const expiresAt = nowMs + ttlMs;
    setBoundedCache(map, cacheKey, { value, expiresAt }, nowMs);
    writeEdgeJsonCache(
        edgeCache,
        cfEdgeRequest(namespace, cacheKey),
        { value, expiresAt },
        Math.max(1, Math.floor(ttlMs / 1000)),
        waitUntil,
    );
}

export function resetCloudflareCacheForTest(): void {
    coreMemoryCache.clear();
    seriesMemoryCache.clear();
}

function buildWebMetricsQuery(spec: CloudflareRangeSpec): string {
    return `
query WebCostMetrics(
  $accountTag: String!
  $scriptName: String!
  $dbId: String!
  $monthStartIso: Time!
  $rangeStartIso: Time!
  $endIso: Time!
  $monthStartDate: Date!
  $storageStartDate: Date!
  $endDate: Date!
) {
  viewer {
    accounts(filter: { accountTag: $accountTag }) {
      workersTotals: workersInvocationsAdaptive(
        limit: 10
        filter: { scriptName: $scriptName, datetime_geq: $monthStartIso, datetime_leq: $endIso }
      ) {
        sum { requests errors subrequests }
        quantiles { cpuTimeP25 cpuTimeP50 cpuTimeP75 cpuTimeP90 cpuTimeP99 cpuTimeP999 }
      }
      workersSeries: workersInvocationsAdaptive(
        limit: ${spec.limit}
        orderBy: [${spec.orderBy}]
        filter: { scriptName: $scriptName, datetime_geq: $rangeStartIso, datetime_leq: $endIso }
      ) {
        dimensions { ${spec.dimension} }
        sum { requests errors }
        quantiles { cpuTimeP50 cpuTimeP99 }
      }
      d1Analytics: d1AnalyticsAdaptiveGroups(
        limit: 100
        filter: { databaseId: $dbId, date_geq: $monthStartDate, date_leq: $endDate }
      ) {
        sum { readQueries writeQueries rowsRead rowsWritten }
      }
      d1Storage: d1StorageAdaptiveGroups(
        limit: 7
        orderBy: [date_DESC]
        filter: { databaseId: $dbId, date_geq: $storageStartDate, date_leq: $endDate }
      ) {
        dimensions { date }
        max { databaseSizeBytes }
      }
    }
  }
}`;
}

function buildWebCoreOnlyQuery(): string {
    return `
query WebCostCore(
  $accountTag: String!
  $scriptName: String!
  $dbId: String!
  $monthStartIso: Time!
  $endIso: Time!
  $monthStartDate: Date!
  $storageStartDate: Date!
  $endDate: Date!
) {
  viewer {
    accounts(filter: { accountTag: $accountTag }) {
      workersTotals: workersInvocationsAdaptive(
        limit: 10
        filter: { scriptName: $scriptName, datetime_geq: $monthStartIso, datetime_leq: $endIso }
      ) {
        sum { requests errors subrequests }
        quantiles { cpuTimeP25 cpuTimeP50 cpuTimeP75 cpuTimeP90 cpuTimeP99 cpuTimeP999 }
      }
      d1Analytics: d1AnalyticsAdaptiveGroups(
        limit: 100
        filter: { databaseId: $dbId, date_geq: $monthStartDate, date_leq: $endDate }
      ) {
        sum { readQueries writeQueries rowsRead rowsWritten }
      }
      d1Storage: d1StorageAdaptiveGroups(
        limit: 7
        orderBy: [date_DESC]
        filter: { databaseId: $dbId, date_geq: $storageStartDate, date_leq: $endDate }
      ) {
        dimensions { date }
        max { databaseSizeBytes }
      }
    }
  }
}`;
}

function buildWorkersSeriesOnlyQuery(spec: CloudflareRangeSpec): string {
    return `
query WebWorkersSeries(
  $accountTag: String!
  $scriptName: String!
  $rangeStartIso: Time!
  $endIso: Time!
) {
  viewer {
    accounts(filter: { accountTag: $accountTag }) {
      workersSeries: workersInvocationsAdaptive(
        limit: ${spec.limit}
        orderBy: [${spec.orderBy}]
        filter: { scriptName: $scriptName, datetime_geq: $rangeStartIso, datetime_leq: $endIso }
      ) {
        dimensions { ${spec.dimension} }
        sum { requests errors }
        quantiles { cpuTimeP50 cpuTimeP99 }
      }
    }
  }
}`;
}

function fetchCfJson(
    fetchImpl: FetchLike,
    url: string,
    init: RequestInit,
): Promise<{ ok: boolean; status: number; data: unknown }> {
    return fetchJsonWithTimeout(fetchImpl, url, init, CLOUDFLARE_TIMEOUT_MS, {
        swallowJsonError: true,
    });
}

export async function fetchCloudflareCostSnapshot(
    env: EnvRecord,
    options?: {
        range?: CostRange;
        includeMetrics?: boolean;
        refresh?: boolean;
        nowMs?: number;
        fetchImpl?: FetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<CloudflareCostSnapshot> {
    const range = options?.range ?? "24h";
    const includeMetrics = options?.includeMetrics !== false;
    const nowMs = options?.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();

    const token = readEnvString(env, "CLOUDFLARE_API_TOKEN");
    const accountId = readEnvString(env, "CLOUDFLARE_ACCOUNT_ID");
    const scriptName = readEnvString(env, "CLOUDFLARE_WORKERS_SCRIPT_NAME") ?? DEFAULT_SCRIPT_NAME;
    const d1DatabaseId = readEnvString(env, "CLOUDFLARE_D1_DATABASE_ID") ?? DEFAULT_D1_DATABASE_ID;
    const plan = resolvePlan(readEnvString(env, "CLOUDFLARE_WORKERS_PLAN"));

    if (!token || !accountId) {
        return {
            configured: false,
            available: false,
            fetched_at: fetchedAt,
            cached: false,
            range,
            plan,
            script_name: scriptName,
            estimated_monthly_usd: 0,
            current_cycle_usd: 0,
            base_plan_usd: plan === "paid" ? 5 : 0,
            overage_monthly_usd: 0,
            overage_cycle_usd: 0,
            breakdown: [],
            worker_summary: null,
            d1: null,
            metrics: [],
            deployments: [],
            latest_deployment: null,
        };
    }

    const coreCacheKey = `${accountId}:${scriptName}:${d1DatabaseId}`;
    const seriesCacheKey = `${accountId}:${scriptName}:${range}`;
    const edgeCache = options?.fetchImpl ? null : getEdgeCache();

    let cachedCore: CachedCloudflareCore | null = null;
    let cachedSeries: CachedCloudflareSeries | null = null;

    if (!options?.refresh) {
        [cachedCore, cachedSeries] = await Promise.all([
            readCloudflareCache(coreMemoryCache, edgeCache, "core", coreCacheKey, nowMs),
            includeMetrics
                ? readCloudflareCache(seriesMemoryCache, edgeCache, "series", seriesCacheKey, nowMs)
                : Promise.resolve(null),
        ]);
    }

    const window = monthWindowUtc(nowMs);
    const rangeSpec = cloudflareRangeSpec(range);

    const assembleSnapshot = (
        core: CachedCloudflareCore,
        series: CachedCloudflareSeries | null,
        cached: boolean,
    ): CloudflareCostSnapshot => {
        const effectiveWorker: CloudflareWorkerSummary = core.worker_summary ?? {
            requests: 0,
            errors: 0,
            subrequests: 0,
            cpu_p50_ms: 0,
            cpu_p99_ms: 0,
        };
        const computed = calculateCloudflareCostBreakdown({
            plan,
            worker: effectiveWorker,
            d1: core.d1,
            observedMs: window.observedMs,
            cycleMs: window.cycleMs,
        });
        const billingWindow: CloudflareBillingWindow = {
            start: window.startIso,
            end: window.endIso,
            observed_hours: Math.round((window.observedMs / 3_600_000) * 10) / 10,
        };
        const metricsList = includeMetrics ? (series?.metrics ?? []) : [];
        const available = core.available || metricsList.length > 0;
        return {
            configured: true,
            available,
            fetched_at: (includeMetrics ? series?.fetched_at : undefined) || core.fetched_at,
            cached,
            error: core.error ?? (includeMetrics ? series?.error : undefined),
            range,
            plan,
            script_name: scriptName,
            estimated_monthly_usd: computed.estimatedMonthlyUsd,
            current_cycle_usd: computed.currentCycleUsd,
            base_plan_usd: computed.basePlanUsd,
            overage_monthly_usd: computed.overageMonthlyUsd,
            overage_cycle_usd: computed.overageCycleUsd,
            billing_window: billingWindow,
            breakdown: computed.breakdown,
            worker_summary: core.worker_summary,
            d1: core.d1,
            metrics: metricsList,
            deployments: core.deployments,
            latest_deployment: core.latest_deployment,
        };
    };

    if (cachedCore && (!includeMetrics || cachedSeries)) {
        return assembleSnapshot(cachedCore, cachedSeries, true);
    }

    const fetchImpl = options?.fetchImpl ?? fetch;
    const rangeStartIso = new Date(nowMs - rangeSpec.windowMs).toISOString();
    const storageStartDate = new Date(nowMs - 7 * DAY_MS).toISOString().slice(0, 10);
    const nowIso = new Date(nowMs).toISOString();

    const headers: Record<string, string> = {
        Authorization: `Bearer ${token}`,
        "Content-Type": "application/json",
        Accept: "application/json",
    };

    const needCore = !cachedCore;
    const needSeries = includeMetrics && !cachedSeries;

    let resolvedCore: CachedCloudflareCore;
    let resolvedSeries: CachedCloudflareSeries | null;

    if (needCore && needSeries) {
        // Cold load: fetch both core + series in 1 consolidated GraphQL POST + 1 deployments GET (2 total).
        const coreErrors: string[] = [];
        const seriesErrors: string[] = [];
        const [gqlRes, depRes] = await Promise.all([
            fetchCfJson(fetchImpl, CLOUDFLARE_GRAPHQL_ENDPOINT, {
                method: "POST",
                headers,
                body: JSON.stringify({
                    query: buildWebMetricsQuery(rangeSpec),
                    variables: {
                        accountTag: accountId,
                        scriptName,
                        dbId: d1DatabaseId,
                        monthStartIso: window.startIso,
                        rangeStartIso,
                        endIso: nowIso,
                        monthStartDate: window.startDate,
                        storageStartDate,
                        endDate: window.endDate,
                    },
                }),
            }).catch((err: unknown) => {
                console.warn("[cloudflare-client] GraphQL request failed", err);
                coreErrors.push("Cloudflare analytics query failed.");
                seriesErrors.push("Cloudflare analytics query failed.");
                return null;
            }),
            fetchCfJson(
                fetchImpl,
                `${CLOUDFLARE_API_BASE}/accounts/${encodeURIComponent(accountId)}/workers/scripts/${encodeURIComponent(scriptName)}/deployments`,
                { method: "GET", headers },
            ).catch((err: unknown) => {
                console.warn("[cloudflare-client] deployments request failed", err);
                coreErrors.push("Cloudflare deployments query failed.");
                return null;
            }),
        ]);

        let workerSummary: CloudflareWorkerSummary | null = null;
        let d1Stats: CloudflareD1Stats | null = null;
        let metrics: CloudflareMetricPoint[] = [];

        if (gqlRes && gqlRes.ok && isRecord(gqlRes.data)) {
            if (Array.isArray(gqlRes.data.errors) && gqlRes.data.errors.length > 0) {
                console.warn("[cloudflare-client] GraphQL errors", gqlRes.data.errors);
                coreErrors.push("Cloudflare analytics returned an error.");
                seriesErrors.push("Cloudflare analytics returned an error.");
            }
            const acct = extractFirstAccount(gqlRes.data);
            if (acct) {
                const parsedCore = parseCloudflareAccountCore(acct);
                workerSummary = parsedCore.workerSummary;
                d1Stats = parsedCore.d1Stats;
                metrics = parseCloudflareWorkersSeries(acct, rangeSpec);
            }
        } else if (gqlRes && !gqlRes.ok) {
            console.warn("[cloudflare-client] GraphQL HTTP error", gqlRes.status);
            coreErrors.push(`Cloudflare analytics returned HTTP ${gqlRes.status}.`);
            seriesErrors.push(`Cloudflare analytics returned HTTP ${gqlRes.status}.`);
        }

        let deployments: CloudflareDeploymentInfo[] = [];
        if (depRes && depRes.ok) {
            deployments = parseDeploymentsPayload(depRes.data);
        } else if (depRes && !depRes.ok) {
            console.warn("[cloudflare-client] deployments HTTP error", depRes.status);
            coreErrors.push(`Cloudflare deployments returned HTTP ${depRes.status}.`);
        }

        const coreAvailable = Boolean(workerSummary || d1Stats || deployments.length > 0);
        resolvedCore = {
            fetched_at: fetchedAt,
            available: coreAvailable,
            error: coreErrors[0],
            worker_summary: workerSummary,
            d1: d1Stats,
            deployments,
            latest_deployment: deployments[0] ?? null,
        };
        resolvedSeries = {
            fetched_at: fetchedAt,
            metrics,
            error: seriesErrors[0],
        };

        if (coreAvailable) {
            const coreTtlMs = resolvedCore.error
                ? CLOUDFLARE_DEGRADED_CACHE_TTL_MS
                : CLOUDFLARE_CACHE_TTL_MS;
            writeCloudflareCache(
                coreMemoryCache,
                edgeCache,
                "core",
                coreCacheKey,
                resolvedCore,
                coreTtlMs,
                nowMs,
                options?.waitUntil,
            );
        }
        if (metrics.length > 0 || seriesErrors.length === 0) {
            const seriesTtlMs = resolvedSeries.error
                ? CLOUDFLARE_DEGRADED_CACHE_TTL_MS
                : CLOUDFLARE_CACHE_TTL_MS;
            writeCloudflareCache(
                seriesMemoryCache,
                edgeCache,
                "series",
                seriesCacheKey,
                resolvedSeries,
                seriesTtlMs,
                nowMs,
                options?.waitUntil,
            );
        }
    } else if (needSeries && cachedCore) {
        // Range switch with warm core cache: query ONLY workersSeries (1 lightweight GraphQL POST, 0 REST calls).
        resolvedCore = cachedCore;
        const seriesErrors: string[] = [];
        const gqlRes = await fetchCfJson(fetchImpl, CLOUDFLARE_GRAPHQL_ENDPOINT, {
            method: "POST",
            headers,
            body: JSON.stringify({
                query: buildWorkersSeriesOnlyQuery(rangeSpec),
                variables: {
                    accountTag: accountId,
                    scriptName,
                    rangeStartIso,
                    endIso: nowIso,
                },
            }),
        }).catch((err: unknown) => {
            console.warn("[cloudflare-client] series GraphQL request failed", err);
            seriesErrors.push("Cloudflare analytics query failed.");
            return null;
        });

        let metrics: CloudflareMetricPoint[] = [];
        if (gqlRes && gqlRes.ok && isRecord(gqlRes.data)) {
            if (Array.isArray(gqlRes.data.errors) && gqlRes.data.errors.length > 0) {
                console.warn("[cloudflare-client] series GraphQL errors", gqlRes.data.errors);
                seriesErrors.push("Cloudflare analytics returned an error.");
            }
            const acct = extractFirstAccount(gqlRes.data);
            if (acct) {
                metrics = parseCloudflareWorkersSeries(acct, rangeSpec);
            }
        } else if (gqlRes && !gqlRes.ok) {
            console.warn("[cloudflare-client] series GraphQL HTTP error", gqlRes.status);
            seriesErrors.push(`Cloudflare analytics returned HTTP ${gqlRes.status}.`);
        }

        resolvedSeries = {
            fetched_at: fetchedAt,
            metrics,
            error: seriesErrors[0],
        };
        if (metrics.length > 0 || seriesErrors.length === 0) {
            const seriesTtlMs = resolvedSeries.error
                ? CLOUDFLARE_DEGRADED_CACHE_TTL_MS
                : CLOUDFLARE_CACHE_TTL_MS;
            writeCloudflareCache(
                seriesMemoryCache,
                edgeCache,
                "series",
                seriesCacheKey,
                resolvedSeries,
                seriesTtlMs,
                nowMs,
                options?.waitUntil,
            );
        }
    } else {
        // Core expired while series is still fresh (or `includeMetrics: false`): refresh core + deployments only.
        resolvedSeries = includeMetrics ? cachedSeries! : null;
        const coreErrors: string[] = [];
        const [gqlRes, depRes] = await Promise.all([
            fetchCfJson(fetchImpl, CLOUDFLARE_GRAPHQL_ENDPOINT, {
                method: "POST",
                headers,
                body: JSON.stringify({
                    query: buildWebCoreOnlyQuery(),
                    variables: {
                        accountTag: accountId,
                        scriptName,
                        dbId: d1DatabaseId,
                        monthStartIso: window.startIso,
                        endIso: nowIso,
                        monthStartDate: window.startDate,
                        storageStartDate,
                        endDate: window.endDate,
                    },
                }),
            }).catch((err: unknown) => {
                console.warn("[cloudflare-client] core GraphQL request failed", err);
                coreErrors.push("Cloudflare analytics query failed.");
                return null;
            }),
            fetchCfJson(
                fetchImpl,
                `${CLOUDFLARE_API_BASE}/accounts/${encodeURIComponent(accountId)}/workers/scripts/${encodeURIComponent(scriptName)}/deployments`,
                { method: "GET", headers },
            ).catch((err: unknown) => {
                console.warn("[cloudflare-client] deployments request failed", err);
                coreErrors.push("Cloudflare deployments query failed.");
                return null;
            }),
        ]);

        let workerSummary: CloudflareWorkerSummary | null = null;
        let d1Stats: CloudflareD1Stats | null = null;
        if (gqlRes && gqlRes.ok && isRecord(gqlRes.data)) {
            if (Array.isArray(gqlRes.data.errors) && gqlRes.data.errors.length > 0) {
                console.warn("[cloudflare-client] core GraphQL errors", gqlRes.data.errors);
                coreErrors.push("Cloudflare analytics returned an error.");
            }
            const acct = extractFirstAccount(gqlRes.data);
            if (acct) {
                const parsedCore = parseCloudflareAccountCore(acct);
                workerSummary = parsedCore.workerSummary;
                d1Stats = parsedCore.d1Stats;
            }
        } else if (gqlRes && !gqlRes.ok) {
            console.warn("[cloudflare-client] core GraphQL HTTP error", gqlRes.status);
            coreErrors.push(`Cloudflare analytics returned HTTP ${gqlRes.status}.`);
        }

        let deployments: CloudflareDeploymentInfo[] = [];
        if (depRes && depRes.ok) {
            deployments = parseDeploymentsPayload(depRes.data);
        } else if (depRes && !depRes.ok) {
            console.warn("[cloudflare-client] deployments HTTP error", depRes.status);
            coreErrors.push(`Cloudflare deployments returned HTTP ${depRes.status}.`);
        }

        const coreAvailable = Boolean(workerSummary || d1Stats || deployments.length > 0);
        resolvedCore = {
            fetched_at: fetchedAt,
            available: coreAvailable,
            error: coreErrors[0],
            worker_summary: workerSummary,
            d1: d1Stats,
            deployments,
            latest_deployment: deployments[0] ?? null,
        };
        if (coreAvailable) {
            const coreTtlMs = resolvedCore.error
                ? CLOUDFLARE_DEGRADED_CACHE_TTL_MS
                : CLOUDFLARE_CACHE_TTL_MS;
            writeCloudflareCache(
                coreMemoryCache,
                edgeCache,
                "core",
                coreCacheKey,
                resolvedCore,
                coreTtlMs,
                nowMs,
                options?.waitUntil,
            );
        }
    }

    return assembleSnapshot(resolvedCore, resolvedSeries, false);
}
