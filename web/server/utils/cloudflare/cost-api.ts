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
import { createTwoTierCache, getEdgeCache } from "../edge-cache";
import { isRecord, readEnvString } from "../env";
import type { EnvRecord } from "../env";
import { fetchJsonWithTimeout } from "../http-client";
import type { FetchLike } from "../http-client";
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
} from "./cost-calc";
import type { CloudflareRangeSpec } from "./cost-calc";

const CLOUDFLARE_GRAPHQL_ENDPOINT = "https://api.cloudflare.com/client/v4/graphql";
const CLOUDFLARE_API_BASE = "https://api.cloudflare.com/client/v4";
const CLOUDFLARE_CACHE_PREFIX = "/__internal-cache/cloudflare-cost-v4";
const DEFAULT_SCRIPT_NAME = "voicett-web";
const CLOUDFLARE_TIMEOUT_MS = 8_000;
const CLOUDFLARE_CACHE_TTL_MS = 120_000;
export const CLOUDFLARE_DEGRADED_CACHE_TTL_MS = 20_000;
const MAX_CACHE_ENTRIES = 32;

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

const coreCache = createTwoTierCache<CachedCloudflareCore>({
    prefix: CLOUDFLARE_CACHE_PREFIX,
    namespace: "core",
    maxEntries: MAX_CACHE_ENTRIES,
});

const seriesCache = createTwoTierCache<CachedCloudflareSeries>({
    prefix: CLOUDFLARE_CACHE_PREFIX,
    namespace: "series",
    maxEntries: MAX_CACHE_ENTRIES,
});

export function resetCloudflareCacheForTest(): void {
    coreCache.clear();
    seriesCache.clear();
}

/**
 * Builds the exact Cloudflare GraphQL Analytics query and variable map needed for the
 * uncached slice(s): combined core+series on cold load, core-only, or series-only on range switch.
 */
function buildCloudflareAnalyticsRequest(params: {
    needCore: boolean;
    needSeries: boolean;
    accountId: string;
    scriptName: string;
    d1DatabaseId: string;
    rangeSpec: CloudflareRangeSpec;
    window: { startIso: string; startDate: string; endDate: string };
    rangeStartIso: string;
    storageStartDate: string;
    nowIso: string;
}): { query: string; variables: Record<string, string> } {
    const { needCore, needSeries, rangeSpec } = params;
    const opName =
        needCore && needSeries ? "WebCostMetrics" : needCore ? "WebCostCore" : "WebWorkersSeries";

    const varDecls: string[] = ["$accountTag: String!", "$scriptName: String!"];
    const fields: string[] = [];
    const variables: Record<string, string> = {
        accountTag: params.accountId,
        scriptName: params.scriptName,
        endIso: params.nowIso,
    };

    if (needCore) {
        varDecls.push("$dbId: String!", "$monthStartIso: Time!");
        fields.push(`      workersTotals: workersInvocationsAdaptive(
        limit: 10
        filter: { scriptName: $scriptName, datetime_geq: $monthStartIso, datetime_leq: $endIso }
      ) {
        sum { requests errors subrequests }
        quantiles { cpuTimeP25 cpuTimeP50 cpuTimeP75 cpuTimeP90 cpuTimeP99 cpuTimeP999 }
      }`);
        variables.dbId = params.d1DatabaseId;
        variables.monthStartIso = params.window.startIso;
    }

    if (needSeries) {
        varDecls.push("$rangeStartIso: Time!");
        fields.push(`      workersSeries: workersInvocationsAdaptive(
        limit: ${rangeSpec.limit}
        orderBy: [${rangeSpec.orderBy}]
        filter: { scriptName: $scriptName, datetime_geq: $rangeStartIso, datetime_leq: $endIso }
      ) {
        dimensions { ${rangeSpec.dimension} }
        sum { requests errors }
        quantiles { cpuTimeP50 cpuTimeP99 }
      }`);
        variables.rangeStartIso = params.rangeStartIso;
    }

    varDecls.push("$endIso: Time!");

    if (needCore) {
        varDecls.push("$monthStartDate: Date!", "$storageStartDate: Date!", "$endDate: Date!");
        fields.push(
            `      d1Analytics: d1AnalyticsAdaptiveGroups(
        limit: 100
        filter: { databaseId: $dbId, date_geq: $monthStartDate, date_leq: $endDate }
      ) {
        sum { readQueries writeQueries rowsRead rowsWritten }
      }`,
            `      d1Storage: d1StorageAdaptiveGroups(
        limit: 7
        orderBy: [date_DESC]
        filter: { databaseId: $dbId, date_geq: $storageStartDate, date_leq: $endDate }
      ) {
        dimensions { date }
        max { databaseSizeBytes }
      }`,
        );
        variables.monthStartDate = params.window.startDate;
        variables.storageStartDate = params.storageStartDate;
        variables.endDate = params.window.endDate;
    }

    const query = `
query ${opName}(
  ${varDecls.join("\n  ")}
) {
  viewer {
    accounts(filter: { accountTag: $accountTag }) {
${fields.join("\n")}
    }
  }
}`;
    return { query, variables };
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

function assembleCloudflareSnapshot(params: {
    plan: ReturnType<typeof resolvePlan>;
    range: CostRange;
    scriptName: string;
    includeMetrics: boolean;
    window: ReturnType<typeof monthWindowUtc>;
    core: CachedCloudflareCore;
    series: CachedCloudflareSeries | null;
    cached: boolean;
}): CloudflareCostSnapshot {
    const { plan, range, scriptName, includeMetrics, window, core, series, cached } = params;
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
            coreCache.read(edgeCache, coreCacheKey, nowMs),
            includeMetrics
                ? seriesCache.read(edgeCache, seriesCacheKey, nowMs)
                : Promise.resolve(null),
        ]);
    }

    const window = monthWindowUtc(nowMs);
    const rangeSpec = cloudflareRangeSpec(range);

    if (cachedCore && (!includeMetrics || cachedSeries)) {
        return assembleCloudflareSnapshot({
            plan,
            range,
            scriptName,
            includeMetrics,
            window,
            core: cachedCore,
            series: cachedSeries,
            cached: true,
        });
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

    const gqlBody = buildCloudflareAnalyticsRequest({
        needCore,
        needSeries,
        accountId,
        scriptName,
        d1DatabaseId,
        rangeSpec,
        window,
        rangeStartIso,
        storageStartDate,
        nowIso,
    });

    const coreErrors: string[] = [];
    const seriesErrors: string[] = [];
    const pushGqlError = (msg: string): void => {
        if (needCore) {
            coreErrors.push(msg);
        }
        if (needSeries) {
            seriesErrors.push(msg);
        }
    };

    const [gqlRes, depRes] = await Promise.all([
        fetchCfJson(fetchImpl, CLOUDFLARE_GRAPHQL_ENDPOINT, {
            method: "POST",
            headers,
            body: JSON.stringify(gqlBody),
        }).catch((err: unknown) => {
            console.warn("[cloudflare-client] GraphQL request failed", err);
            pushGqlError("Cloudflare analytics query failed.");
            return null;
        }),
        needCore
            ? fetchCfJson(
                  fetchImpl,
                  `${CLOUDFLARE_API_BASE}/accounts/${encodeURIComponent(accountId)}/workers/scripts/${encodeURIComponent(scriptName)}/deployments`,
                  { method: "GET", headers },
              ).catch((err: unknown) => {
                  console.warn("[cloudflare-client] deployments request failed", err);
                  coreErrors.push("Cloudflare deployments query failed.");
                  return null;
              })
            : Promise.resolve(null),
    ]);

    let workerSummary: CloudflareWorkerSummary | null = null;
    let d1Stats: CloudflareD1Stats | null = null;
    let metrics: CloudflareMetricPoint[] = [];

    if (gqlRes && gqlRes.ok && isRecord(gqlRes.data)) {
        if (Array.isArray(gqlRes.data.errors) && gqlRes.data.errors.length > 0) {
            console.warn("[cloudflare-client] GraphQL errors", gqlRes.data.errors);
            pushGqlError("Cloudflare analytics returned an error.");
        }
        const acct = extractFirstAccount(gqlRes.data);
        if (acct) {
            if (needCore) {
                const parsedCore = parseCloudflareAccountCore(acct);
                workerSummary = parsedCore.workerSummary;
                d1Stats = parsedCore.d1Stats;
            }
            if (needSeries) {
                metrics = parseCloudflareWorkersSeries(acct, rangeSpec);
            }
        }
    } else if (gqlRes && !gqlRes.ok) {
        console.warn("[cloudflare-client] GraphQL HTTP error", gqlRes.status);
        pushGqlError(`Cloudflare analytics returned HTTP ${gqlRes.status}.`);
    }

    let resolvedCore: CachedCloudflareCore;
    if (needCore) {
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
            coreCache.write(
                edgeCache,
                coreCacheKey,
                resolvedCore,
                coreTtlMs,
                nowMs,
                options?.waitUntil,
            );
        }
    } else {
        resolvedCore = cachedCore!;
    }

    let resolvedSeries: CachedCloudflareSeries | null;
    if (needSeries) {
        resolvedSeries = {
            fetched_at: fetchedAt,
            metrics,
            error: seriesErrors[0],
        };
        if (metrics.length > 0 || seriesErrors.length === 0) {
            const seriesTtlMs = resolvedSeries.error
                ? CLOUDFLARE_DEGRADED_CACHE_TTL_MS
                : CLOUDFLARE_CACHE_TTL_MS;
            seriesCache.write(
                edgeCache,
                seriesCacheKey,
                resolvedSeries,
                seriesTtlMs,
                nowMs,
                options?.waitUntil,
            );
        }
    } else {
        resolvedSeries = includeMetrics ? cachedSeries : null;
    }

    return assembleCloudflareSnapshot({
        plan,
        range,
        scriptName,
        includeMetrics,
        window,
        core: resolvedCore,
        series: resolvedSeries,
        cached: false,
    });
}
