import type {
    CloudflareBillingWindow,
    CloudflareCostBreakdownItem,
    CloudflareCostSnapshot,
    CloudflareD1Stats,
    CloudflareDeploymentInfo,
    CloudflareMetricPoint,
    CloudflareWorkerSummary,
    CloudflareWorkersPlan,
} from "../../shared/types/cloudflare";
import type { CostRange } from "../../shared/types/railway";
import { formatBytes, formatCompactNumber } from "../../shared/utils/format";
import { type EnvRecord, isRecord, readEnvString } from "./env";
import type { FetchLike } from "./voicett-client";

const CLOUDFLARE_GRAPHQL_ENDPOINT = "https://api.cloudflare.com/client/v4/graphql";
const CLOUDFLARE_API_BASE = "https://api.cloudflare.com/client/v4";
const DEFAULT_SCRIPT_NAME = "voicett-web";
const DEFAULT_D1_DATABASE_ID = "047f929a-6fcd-4897-b4f6-f5f46e00fbaf";
const CLOUDFLARE_TIMEOUT_MS = 8_000;
const CLOUDFLARE_CACHE_TTL_MS = 120_000;
export const CLOUDFLARE_DEGRADED_CACHE_TTL_MS = 20_000;
const MAX_CACHE_ENTRIES = 32;
const DEFAULT_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";
const DAY_MS = 24 * 3600 * 1000;
const MIN_OBSERVED_MS = 15 * 60 * 1000;
const GB_BYTES = 1024 * 1024 * 1024;
const D1_INCLUDED_STORAGE_BYTES = 5 * GB_BYTES;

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

interface WorkerCacheStorage {
    default?: Cache;
}

function getEdgeCache(): Cache | null {
    if (typeof caches === "undefined") {
        return null;
    }
    const storage = caches as unknown as WorkerCacheStorage;
    return storage.default ?? null;
}

function edgeCacheRequest(namespace: "core" | "series", cacheKey: string): Request {
    return new Request(
        `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/cloudflare-cost-v2/${namespace}/${encodeURIComponent(cacheKey)}`,
    );
}

function setBoundedCache<T>(
    map: Map<string, MemoryCacheEntry<T>>,
    key: string,
    entry: MemoryCacheEntry<T>,
    nowMs: number,
): void {
    map.delete(key);
    map.set(key, entry);
    if (map.size <= MAX_CACHE_ENTRIES) {
        return;
    }
    for (const [candidateKey, candidate] of map) {
        if (candidate.expiresAt <= nowMs) {
            map.delete(candidateKey);
        }
    }
    while (map.size > MAX_CACHE_ENTRIES) {
        const oldest = map.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        map.delete(oldest);
    }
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
            map.delete(cacheKey);
            map.set(cacheKey, mem);
            return mem.value;
        }
        map.delete(cacheKey);
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeCacheRequest(namespace, cacheKey));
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
    if (edgeCache) {
        const ttlSec = Math.max(1, Math.floor(ttlMs / 1000));
        const putWork = edgeCache
            .put(
                edgeCacheRequest(namespace, cacheKey),
                new Response(JSON.stringify({ value, expiresAt }), {
                    headers: {
                        "Content-Type": "application/json",
                        "Cache-Control": `public, max-age=${ttlSec}`,
                    },
                }),
            )
            .catch(() => undefined);
        if (waitUntil) {
            waitUntil(putWork);
        } else {
            void putWork;
        }
    }
}

export function resetCloudflareCacheForTest(): void {
    coreMemoryCache.clear();
    seriesMemoryCache.clear();
}

export function normalizeCloudflareRange(raw: string | undefined): CostRange {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "1h":
            return "1h";
        case "6h":
            return "6h";
        case "3d":
            return "3d";
        case "7d":
            return "7d";
        case "30d":
            return "30d";
        default:
            return "24h";
    }
}

interface CloudflareRangeSpec {
    windowMs: number;
    dimension: "datetimeMinute" | "datetimeFiveMinutes" | "datetimeHour" | "date";
    orderBy: string;
    limit: number;
}

function cloudflareRangeSpec(range: CostRange): CloudflareRangeSpec {
    switch (range) {
        case "1h":
            return {
                windowMs: 3600 * 1000,
                dimension: "datetimeMinute",
                orderBy: "datetimeMinute_ASC",
                limit: 100,
            };
        case "6h":
            return {
                windowMs: 6 * 3600 * 1000,
                dimension: "datetimeFiveMinutes",
                orderBy: "datetimeFiveMinutes_ASC",
                limit: 100,
            };
        case "24h":
            return {
                windowMs: 24 * 3600 * 1000,
                dimension: "datetimeHour",
                orderBy: "datetimeHour_ASC",
                limit: 48,
            };
        case "3d":
            return {
                windowMs: 3 * 24 * 3600 * 1000,
                dimension: "datetimeHour",
                orderBy: "datetimeHour_ASC",
                limit: 96,
            };
        case "7d":
            return {
                windowMs: 7 * 24 * 3600 * 1000,
                dimension: "datetimeHour",
                orderBy: "datetimeHour_ASC",
                limit: 200,
            };
        case "30d":
            return {
                windowMs: 30 * 24 * 3600 * 1000,
                dimension: "date",
                orderBy: "date_ASC",
                limit: 40,
            };
    }
}

function resolvePlan(raw: string | undefined): CloudflareWorkersPlan {
    return (raw ?? "").trim().toLowerCase() === "free" ? "free" : "paid";
}

function readNum(val: unknown): number {
    return typeof val === "number" && Number.isFinite(val) ? val : 0;
}

function readOptionalNonNegNum(val: unknown): number | undefined {
    return typeof val === "number" && Number.isFinite(val) && val >= 0 ? val : undefined;
}

function roundMs(us: number): number {
    return Math.round((us / 1000) * 100) / 100;
}

function roundUsd(v: number): number {
    return Math.round(v * 10_000) / 10_000;
}

/**
 * Estimates mean CPU time per request (ms) from available Cloudflare Workers GraphQL
 * quantiles (`cpuTimeP25..cpuTimeP999`) via piecewise-linear trapezoidal integration over [0, 1].
 * Backward-compatible when only `cpu_p50_ms` and `cpu_p99_ms` are provided.
 */
export function estimateMeanCpuMsFromQuantiles(worker: CloudflareWorkerSummary): number {
    const rawPoints: Array<{ p: number; value: number }> = [];
    const candidates: Array<{ p: number; value: number | undefined }> = [
        { p: 0.25, value: worker.cpu_p25_ms },
        { p: 0.5, value: worker.cpu_p50_ms },
        { p: 0.75, value: worker.cpu_p75_ms },
        { p: 0.9, value: worker.cpu_p90_ms },
        { p: 0.99, value: worker.cpu_p99_ms },
        { p: 0.999, value: worker.cpu_p999_ms },
    ];

    for (const candidate of candidates) {
        if (
            typeof candidate.value === "number" &&
            Number.isFinite(candidate.value) &&
            candidate.value >= 0
        ) {
            rawPoints.push({ p: candidate.p, value: candidate.value });
        }
    }

    if (rawPoints.length === 0) {
        return 0;
    }

    // Enforce monotonic non-decreasing quantile curve in case an omitted quantile defaulted to 0.
    const points: Array<{ p: number; value: number }> = [];
    let runningMax = 0;
    for (const pt of rawPoints) {
        runningMax = Math.max(runningMax, pt.value);
        points.push({ p: pt.p, value: runningMax });
    }

    const first = points[0]!;
    let integral = first.p * first.value;
    for (let i = 1; i < points.length; i++) {
        const prev = points[i - 1]!;
        const curr = points[i]!;
        integral += ((curr.p - prev.p) * (prev.value + curr.value)) / 2;
    }
    const last = points[points.length - 1]!;
    integral += (1 - last.p) * last.value;

    return Math.round(integral * 100) / 100;
}

function monthWindowUtc(nowMs: number): {
    startIso: string;
    endIso: string;
    startDate: string;
    endDate: string;
    cycleMs: number;
    observedMs: number;
} {
    const now = new Date(nowMs);
    const year = now.getUTCFullYear();
    const month = now.getUTCMonth();
    const startMs = Date.UTC(year, month, 1, 0, 0, 0);
    const nextMonthMs = Date.UTC(year, month + 1, 1, 0, 0, 0);
    const cycleMs = Math.max(28 * DAY_MS, nextMonthMs - startMs);
    const observedMs = Math.max(MIN_OBSERVED_MS, nowMs - startMs);
    return {
        startIso: new Date(startMs).toISOString(),
        endIso: new Date(nextMonthMs).toISOString(),
        startDate: new Date(startMs).toISOString().slice(0, 10),
        endDate: now.toISOString().slice(0, 10),
        cycleMs,
        observedMs,
    };
}

export function calculateCloudflareCostBreakdown(params: {
    plan: CloudflareWorkersPlan;
    worker: CloudflareWorkerSummary;
    d1: CloudflareD1Stats | null;
    observedMs: number;
    cycleMs: number;
}): {
    basePlanUsd: number;
    currentCycleUsd: number;
    estimatedMonthlyUsd: number;
    breakdown: CloudflareCostBreakdownItem[];
} {
    const multiplier = params.cycleMs / Math.max(MIN_OBSERVED_MS, params.observedMs);
    const observedDays = Math.max(1, params.observedMs / DAY_MS);
    const basePlanUsd = params.plan === "paid" ? 5 : 0;

    const projRequests = params.worker.requests * multiplier;
    const estMeanCpuMs = estimateMeanCpuMsFromQuantiles(params.worker);
    const estCpuMsMonth = params.worker.requests * estMeanCpuMs;
    const projCpuMs = estCpuMsMonth * multiplier;
    const rowsRead = params.d1?.rows_read ?? 0;
    const rowsWritten = params.d1?.rows_written ?? 0;
    const storageBytes = params.d1?.database_size_bytes ?? 0;
    const projRowsRead = rowsRead * multiplier;
    const projRowsWritten = rowsWritten * multiplier;
    const storageGb = storageBytes / GB_BYTES;

    let reqOverageCur = 0;
    let reqOverageEst = 0;
    let cpuOverageCur = 0;
    let cpuOverageEst = 0;
    let d1ReadCur = 0;
    let d1ReadEst = 0;
    let d1WriteCur = 0;
    let d1WriteEst = 0;
    let d1StorageEst = 0;

    if (params.plan === "paid") {
        // Cloudflare Workers Paid ($5/mo base): 10M requests, 30M CPU-ms,
        // D1 25B rows read, 50M rows written, 5 GB storage included.
        reqOverageCur = (Math.max(0, params.worker.requests - 10_000_000) / 1_000_000) * 0.3;
        reqOverageEst = (Math.max(0, projRequests - 10_000_000) / 1_000_000) * 0.3;
        cpuOverageCur = (Math.max(0, estCpuMsMonth - 30_000_000) / 1_000_000) * 0.02;
        cpuOverageEst = (Math.max(0, projCpuMs - 30_000_000) / 1_000_000) * 0.02;
        d1ReadCur = (Math.max(0, rowsRead - 25_000_000_000) / 1_000_000) * 0.001;
        d1ReadEst = (Math.max(0, projRowsRead - 25_000_000_000) / 1_000_000) * 0.001;
        d1WriteCur = (Math.max(0, rowsWritten - 50_000_000) / 1_000_000) * 1.0;
        d1WriteEst = (Math.max(0, projRowsWritten - 50_000_000) / 1_000_000) * 1.0;
        d1StorageEst = Math.max(0, storageGb - 5) * 0.75;
    }

    const breakdown: CloudflareCostBreakdownItem[] = [];
    if (params.plan === "paid") {
        breakdown.push({
            key: "base_plan",
            label: "Base plan",
            current_value: 1,
            display_usage: "Active",
            included_quota: "Monthly subscription",
            estimated_usd: 5,
        });
    }

    const dailyRequests = params.worker.requests / observedDays;
    const dailyRowsRead = rowsRead / observedDays;
    const dailyRowsWritten = rowsWritten / observedDays;

    breakdown.push(
        {
            key: "workers_requests",
            label: "Edge requests",
            current_value:
                params.plan === "paid" ? params.worker.requests : Math.round(dailyRequests),
            display_usage:
                params.plan === "paid"
                    ? `${formatCompactNumber(params.worker.requests)} reqs`
                    : `${formatCompactNumber(dailyRequests)} reqs / day`,
            included_quota: params.plan === "paid" ? "10M / mo" : "100K / day",
            estimated_usd: roundUsd(reqOverageEst),
        },
        {
            key: "workers_cpu",
            label: "CPU time (P50 / P99)",
            current_value: params.worker.cpu_p50_ms,
            display_usage: `${params.worker.cpu_p50_ms.toFixed(1)} / ${params.worker.cpu_p99_ms.toFixed(1)} ms`,
            included_quota: params.plan === "paid" ? "30M CPU-ms / mo" : "10 ms / req",
            estimated_usd: roundUsd(cpuOverageEst),
        },
        {
            key: "d1_rows_read",
            label: "Database reads",
            current_value: params.plan === "paid" ? rowsRead : Math.round(dailyRowsRead),
            display_usage:
                params.plan === "paid"
                    ? `${formatCompactNumber(rowsRead)} rows`
                    : `${formatCompactNumber(dailyRowsRead)} rows / day`,
            included_quota: params.plan === "paid" ? "25B / mo" : "5M / day",
            estimated_usd: roundUsd(d1ReadEst),
        },
        {
            key: "d1_rows_written",
            label: "Database writes",
            current_value: params.plan === "paid" ? rowsWritten : Math.round(dailyRowsWritten),
            display_usage:
                params.plan === "paid"
                    ? `${formatCompactNumber(rowsWritten)} rows`
                    : `${formatCompactNumber(dailyRowsWritten)} rows / day`,
            included_quota: params.plan === "paid" ? "50M / mo" : "100K / day",
            estimated_usd: roundUsd(d1WriteEst),
        },
        {
            key: "d1_storage",
            label: "Database storage",
            current_value: storageBytes,
            display_usage: formatBytes(storageBytes),
            included_quota: "5 GB",
            estimated_usd: roundUsd(d1StorageEst),
        },
    );

    const currentCycleUsd = roundUsd(
        basePlanUsd + reqOverageCur + cpuOverageCur + d1ReadCur + d1WriteCur + d1StorageEst,
    );
    const estimatedMonthlyUsd = roundUsd(
        basePlanUsd + reqOverageEst + cpuOverageEst + d1ReadEst + d1WriteEst + d1StorageEst,
    );

    return {
        basePlanUsd,
        currentCycleUsd,
        estimatedMonthlyUsd,
        breakdown,
    };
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
        quantiles { cpuTimeP50 }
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
        quantiles { cpuTimeP50 }
      }
    }
  }
}`;
}

function parseSeriesTimestampMs(raw: unknown): number {
    if (typeof raw !== "string" || raw.trim().length === 0) {
        return Number.NaN;
    }
    const trimmed = raw.trim();
    if (/^\d{4}-\d{2}-\d{2}$/.test(trimmed)) {
        return Date.parse(`${trimmed}T00:00:00Z`);
    }
    return Date.parse(trimmed);
}

function parseDeploymentsPayload(raw: unknown): CloudflareDeploymentInfo[] {
    if (!isRecord(raw)) {
        return [];
    }
    const result = raw.result;
    let list: unknown[] = [];
    if (Array.isArray(result)) {
        list = result;
    } else if (isRecord(result) && Array.isArray(result.deployments)) {
        list = result.deployments;
    }

    const out: CloudflareDeploymentInfo[] = [];
    for (const item of list.slice(0, 50)) {
        if (!isRecord(item) || typeof item.id !== "string" || typeof item.created_on !== "string") {
            continue;
        }
        const annotations = isRecord(item.annotations) ? item.annotations : null;
        const triggeredBy =
            annotations && typeof annotations["workers/triggered_by"] === "string"
                ? annotations["workers/triggered_by"]
                : undefined;
        let versionId: string | undefined;
        if (Array.isArray(item.versions) && isRecord(item.versions[0])) {
            const v = item.versions[0].version_id;
            if (typeof v === "string") {
                versionId = v;
            }
        }
        out.push({
            id: item.id,
            created_at: item.created_on,
            source: typeof item.source === "string" ? item.source : undefined,
            triggered_by: triggeredBy,
            version_id: versionId,
        });
    }
    return out;
}

function parseCloudflareAccountCore(acct: Record<string, unknown>): {
    workerSummary: CloudflareWorkerSummary | null;
    d1Stats: CloudflareD1Stats | null;
} {
    let totalReqs = 0;
    let totalErrors = 0;
    let totalSubreqs = 0;
    let cpuP25Us: number | undefined;
    let cpuP50Us = 0;
    let cpuP75Us: number | undefined;
    let cpuP90Us: number | undefined;
    let cpuP99Us = 0;
    let cpuP999Us: number | undefined;

    if (Array.isArray(acct.workersTotals)) {
        for (const row of acct.workersTotals) {
            if (!isRecord(row)) {
                continue;
            }
            if (isRecord(row.sum)) {
                totalReqs += readNum(row.sum.requests);
                totalErrors += readNum(row.sum.errors);
                totalSubreqs += readNum(row.sum.subrequests);
            }
            if (isRecord(row.quantiles)) {
                const p25 = readOptionalNonNegNum(row.quantiles.cpuTimeP25);
                if (p25 !== undefined) {
                    cpuP25Us = Math.max(cpuP25Us ?? 0, p25);
                }
                cpuP50Us = Math.max(cpuP50Us, readNum(row.quantiles.cpuTimeP50));
                const p75 = readOptionalNonNegNum(row.quantiles.cpuTimeP75);
                if (p75 !== undefined) {
                    cpuP75Us = Math.max(cpuP75Us ?? 0, p75);
                }
                const p90 = readOptionalNonNegNum(row.quantiles.cpuTimeP90);
                if (p90 !== undefined) {
                    cpuP90Us = Math.max(cpuP90Us ?? 0, p90);
                }
                cpuP99Us = Math.max(cpuP99Us, readNum(row.quantiles.cpuTimeP99));
                const p999 = readOptionalNonNegNum(row.quantiles.cpuTimeP999);
                if (p999 !== undefined) {
                    cpuP999Us = Math.max(cpuP999Us ?? 0, p999);
                }
            }
        }
    }

    const workerSummary: CloudflareWorkerSummary = {
        requests: totalReqs,
        errors: totalErrors,
        subrequests: totalSubreqs,
        ...(cpuP25Us !== undefined ? { cpu_p25_ms: roundMs(cpuP25Us) } : {}),
        cpu_p50_ms: roundMs(cpuP50Us),
        ...(cpuP75Us !== undefined ? { cpu_p75_ms: roundMs(cpuP75Us) } : {}),
        ...(cpuP90Us !== undefined ? { cpu_p90_ms: roundMs(cpuP90Us) } : {}),
        cpu_p99_ms: roundMs(cpuP99Us),
        ...(cpuP999Us !== undefined ? { cpu_p999_ms: roundMs(cpuP999Us) } : {}),
    };
    workerSummary.estimated_cpu_mean_ms = estimateMeanCpuMsFromQuantiles(workerSummary);

    let readQueries = 0;
    let writeQueries = 0;
    let rowsRead = 0;
    let rowsWritten = 0;
    if (Array.isArray(acct.d1Analytics)) {
        for (const row of acct.d1Analytics) {
            if (!isRecord(row) || !isRecord(row.sum)) {
                continue;
            }
            readQueries += readNum(row.sum.readQueries);
            writeQueries += readNum(row.sum.writeQueries);
            rowsRead += readNum(row.sum.rowsRead);
            rowsWritten += readNum(row.sum.rowsWritten);
        }
    }

    let databaseSizeBytes = 0;
    if (Array.isArray(acct.d1Storage)) {
        for (const row of acct.d1Storage) {
            if (isRecord(row) && isRecord(row.max)) {
                const sz = readNum(row.max.databaseSizeBytes);
                if (sz > 0) {
                    databaseSizeBytes = sz;
                    break;
                }
            }
        }
    }

    const d1Stats: CloudflareD1Stats = {
        database_size_bytes: databaseSizeBytes,
        storage_limit_bytes: D1_INCLUDED_STORAGE_BYTES,
        usage_ratio:
            D1_INCLUDED_STORAGE_BYTES > 0
                ? Math.round((databaseSizeBytes / D1_INCLUDED_STORAGE_BYTES) * 10_000) / 10_000
                : 0,
        read_queries: readQueries,
        write_queries: writeQueries,
        rows_read: rowsRead,
        rows_written: rowsWritten,
    };

    return { workerSummary, d1Stats };
}

function parseCloudflareWorkersSeries(
    acct: Record<string, unknown>,
    rangeSpec: CloudflareRangeSpec,
): CloudflareMetricPoint[] {
    const metrics: CloudflareMetricPoint[] = [];
    if (Array.isArray(acct.workersSeries)) {
        for (const row of acct.workersSeries) {
            if (!isRecord(row) || !isRecord(row.dimensions)) {
                continue;
            }
            const dt =
                row.dimensions[rangeSpec.dimension] ??
                row.dimensions.datetimeHour ??
                row.dimensions.datetimeMinute ??
                row.dimensions.datetimeFiveMinutes ??
                row.dimensions.date;
            const parsedMs = parseSeriesTimestampMs(dt);
            if (!Number.isFinite(parsedMs)) {
                continue;
            }
            const sum = isRecord(row.sum) ? row.sum : null;
            const quantiles = isRecord(row.quantiles) ? row.quantiles : null;
            metrics.push({
                ts: Math.floor(parsedMs / 1000),
                requests: sum ? readNum(sum.requests) : 0,
                errors: sum ? readNum(sum.errors) : 0,
                cpu_p50_ms: quantiles ? roundMs(readNum(quantiles.cpuTimeP50)) : 0,
            });
        }
        metrics.sort((a, b) => a.ts - b.ts);
    }
    return metrics;
}

function extractFirstAccount(gqlData: unknown): Record<string, unknown> | null {
    if (!isRecord(gqlData)) {
        return null;
    }
    const viewer =
        isRecord(gqlData.data) && isRecord(gqlData.data.viewer) ? gqlData.data.viewer : null;
    const accounts = viewer && Array.isArray(viewer.accounts) ? viewer.accounts : [];
    return isRecord(accounts[0]) ? accounts[0] : null;
}

async function fetchJsonTimeout(
    fetchImpl: FetchLike,
    url: string,
    init: RequestInit,
): Promise<{ ok: boolean; status: number; data: unknown }> {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), CLOUDFLARE_TIMEOUT_MS);
    try {
        const res = await fetchImpl(url, { ...init, signal: controller.signal });
        if (!res.ok) {
            await res.body?.cancel().catch(() => undefined);
            return { ok: false, status: res.status, data: null };
        }
        const data: unknown = await res.json().catch(() => null);
        return { ok: true, status: res.status, data };
    } finally {
        clearTimeout(timer);
    }
}

export async function fetchCloudflareCostSnapshot(
    env: EnvRecord,
    options?: {
        range?: CostRange;
        refresh?: boolean;
        nowMs?: number;
        fetchImpl?: FetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<CloudflareCostSnapshot> {
    const range = options?.range ?? "24h";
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
            readCloudflareCache(seriesMemoryCache, edgeCache, "series", seriesCacheKey, nowMs),
        ]);
    }

    const window = monthWindowUtc(nowMs);
    const rangeSpec = cloudflareRangeSpec(range);

    const assembleSnapshot = (
        core: CachedCloudflareCore,
        series: CachedCloudflareSeries,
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
        const available = core.available || series.metrics.length > 0;
        return {
            configured: true,
            available,
            fetched_at: series.fetched_at || core.fetched_at,
            cached,
            error: core.error ?? series.error,
            range,
            plan,
            script_name: scriptName,
            estimated_monthly_usd: computed.estimatedMonthlyUsd,
            current_cycle_usd: computed.currentCycleUsd,
            base_plan_usd: computed.basePlanUsd,
            billing_window: billingWindow,
            breakdown: computed.breakdown,
            worker_summary: core.worker_summary,
            d1: core.d1,
            metrics: series.metrics,
            deployments: core.deployments,
            latest_deployment: core.latest_deployment,
        };
    };

    if (cachedCore && cachedSeries) {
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
    const needSeries = !cachedSeries;

    let resolvedCore: CachedCloudflareCore;
    let resolvedSeries: CachedCloudflareSeries;

    if (needCore && needSeries) {
        // Cold load: fetch both core + series in 1 consolidated GraphQL POST + 1 deployments GET (2 total).
        const coreErrors: string[] = [];
        const seriesErrors: string[] = [];
        const [gqlRes, depRes] = await Promise.all([
            fetchJsonTimeout(fetchImpl, CLOUDFLARE_GRAPHQL_ENDPOINT, {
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
            fetchJsonTimeout(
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
        const gqlRes = await fetchJsonTimeout(fetchImpl, CLOUDFLARE_GRAPHQL_ENDPOINT, {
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
        // Core expired while series is still fresh: refresh core + deployments only.
        resolvedSeries = cachedSeries!;
        const coreErrors: string[] = [];
        const [gqlRes, depRes] = await Promise.all([
            fetchJsonTimeout(fetchImpl, CLOUDFLARE_GRAPHQL_ENDPOINT, {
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
            fetchJsonTimeout(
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
