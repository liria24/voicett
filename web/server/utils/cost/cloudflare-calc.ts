import type {
    CloudflareCostBreakdownItem,
    CloudflareD1Stats,
    CloudflareDeploymentInfo,
    CloudflareMetricPoint,
    CloudflareWorkerSummary,
    CloudflareWorkersPlan,
} from "../../../shared/types/cloudflare";
import type { CostRange } from "../../../shared/types/railway";
import { formatBytes, formatCompactNumber } from "../../../shared/utils/format";
import { isRecord } from "../env";

export const DAY_MS = 24 * 3600 * 1000;
const MIN_OBSERVED_MS = 15 * 60 * 1000;
const GB_BYTES = 1024 * 1024 * 1024;
const D1_INCLUDED_STORAGE_BYTES = 5 * GB_BYTES;

export interface CloudflareRangeSpec {
    windowMs: number;
    dimension: "datetimeMinute" | "datetimeFiveMinutes" | "datetimeHour" | "date";
    orderBy: string;
    limit: number;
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

export function cloudflareRangeSpec(range: CostRange): CloudflareRangeSpec {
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

export function resolvePlan(raw: string | undefined): CloudflareWorkersPlan {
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
    const last = points.at(-1)!;
    integral += (1 - last.p) * last.value;

    return Math.round(integral * 100) / 100;
}

export function monthWindowUtc(nowMs: number): {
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
    overageCycleUsd: number;
    overageMonthlyUsd: number;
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

    const roundRatio = (v: number): number =>
        Number.isFinite(v) && v > 0 ? Math.round(v * 10_000) / 10_000 : 0;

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
            usage_ratio: roundRatio(
                params.plan === "paid" ? projRequests / 10_000_000 : dailyRequests / 100_000,
            ),
        },
        {
            key: "workers_cpu",
            label: "CPU time (P50 / P99)",
            current_value: params.worker.cpu_p50_ms,
            display_usage: `${params.worker.cpu_p50_ms.toFixed(1)} / ${params.worker.cpu_p99_ms.toFixed(1)} ms`,
            included_quota: params.plan === "paid" ? "30M CPU-ms / mo" : "10 ms / req",
            estimated_usd: roundUsd(cpuOverageEst),
            usage_ratio: roundRatio(
                params.plan === "paid" ? projCpuMs / 30_000_000 : params.worker.cpu_p99_ms / 10,
            ),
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
            usage_ratio: roundRatio(
                params.plan === "paid" ? projRowsRead / 25_000_000_000 : dailyRowsRead / 5_000_000,
            ),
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
            usage_ratio: roundRatio(
                params.plan === "paid" ? projRowsWritten / 50_000_000 : dailyRowsWritten / 100_000,
            ),
        },
        {
            key: "d1_storage",
            label: "Database storage",
            current_value: storageBytes,
            display_usage: formatBytes(storageBytes),
            included_quota: "5 GB",
            estimated_usd: roundUsd(d1StorageEst),
            usage_ratio: roundRatio(storageBytes / D1_INCLUDED_STORAGE_BYTES),
        },
    );

    const overageCycleUsd = roundUsd(
        reqOverageCur + cpuOverageCur + d1ReadCur + d1WriteCur + d1StorageEst,
    );
    const overageMonthlyUsd = roundUsd(
        reqOverageEst + cpuOverageEst + d1ReadEst + d1WriteEst + d1StorageEst,
    );
    const currentCycleUsd = roundUsd(basePlanUsd + overageCycleUsd);
    const estimatedMonthlyUsd = roundUsd(basePlanUsd + overageMonthlyUsd);

    return {
        basePlanUsd,
        overageCycleUsd,
        overageMonthlyUsd,
        currentCycleUsd,
        estimatedMonthlyUsd,
        breakdown,
    };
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

export function parseDeploymentsPayload(raw: unknown): CloudflareDeploymentInfo[] {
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

export function parseCloudflareAccountCore(acct: Record<string, unknown>): {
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

export function parseCloudflareWorkersSeries(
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
            const p99Us = quantiles ? readOptionalNonNegNum(quantiles.cpuTimeP99) : undefined;
            metrics.push({
                ts: Math.floor(parsedMs / 1000),
                requests: sum ? readNum(sum.requests) : 0,
                errors: sum ? readNum(sum.errors) : 0,
                cpu_p50_ms: quantiles ? roundMs(readNum(quantiles.cpuTimeP50)) : 0,
                ...(p99Us !== undefined ? { cpu_p99_ms: roundMs(p99Us) } : {}),
            });
        }
        metrics.sort((a, b) => a.ts - b.ts);
    }
    return metrics;
}

export function extractFirstAccount(gqlData: unknown): Record<string, unknown> | null {
    if (!isRecord(gqlData)) {
        return null;
    }
    const viewer =
        isRecord(gqlData.data) && isRecord(gqlData.data.viewer) ? gqlData.data.viewer : null;
    const accounts = viewer && Array.isArray(viewer.accounts) ? viewer.accounts : [];
    return isRecord(accounts[0]) ? accounts[0] : null;
}
