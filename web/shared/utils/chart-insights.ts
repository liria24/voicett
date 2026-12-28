import type { CostRange } from "../types/railway";
import type { AdminDailyActivityResponse, DailyActivityItem, TimeRange } from "../types/voicett";
import type { AlignedCloudflareSeries, MergedDualSeries } from "./chart-markers";
import { RAILWAY_MONTHLY_USD_PER_GB, RAILWAY_MONTHLY_USD_PER_VCPU } from "./cost-summary";
import { formatShortMonthUtc } from "./format";
import type { ContiguousTelemetryGrid } from "./timeseries-grid";

export type ActivityHeatmapMetric = "requests" | "vc" | "guilds";

export interface UsageRangeSummary {
    totalRequests: number;
    cacheHits: number;
    synthesized: number;
    errors: number;
    cacheHitRate: number;
    errorRate: number;
    peakRequests: number;
    peakSlotLabel: string | null;
    peakActiveVcs: number;
    weightedP50Ms: number | null;
    peakP95Ms: number | null;
    peakP95SlotLabel: string | null;
    weightedRtf: number | null;
    voicevoxRequests: number;
    chibiRequests: number;
    openjtalkRequests: number;
    slotUnitSuffix: string;
}

export function slotUnitSuffixForUsageRange(range: TimeRange): string {
    switch (range) {
        case "24h":
            return "/h";
        case "7d":
            return "/3h";
        case "30d":
            return "/d";
    }
}

export function computeUsageRangeSummary(
    grid: ContiguousTelemetryGrid,
    range: TimeRange,
): UsageRangeSummary {
    let totalRequests = 0;
    let cacheHits = 0;
    let synthesized = 0;
    let errors = 0;
    let peakRequests = 0;
    let peakSlotLabel: string | null = null;
    let peakActiveVcs = 0;
    let p50Sum = 0;
    let p50Weight = 0;
    let peakP95Ms: number | null = null;
    let peakP95SlotLabel: string | null = null;
    let rtfSum = 0;
    let rtfWeight = 0;
    let voicevoxRequests = 0;
    let chibiRequests = 0;
    let openjtalkRequests = 0;

    for (let i = 0; i < grid.slots.length; i++) {
        const s = grid.slots[i]!;
        const label = grid.labels[i] ?? null;
        totalRequests += s.requests;
        cacheHits += s.cacheHits;
        synthesized += s.synthesizedRequests;
        errors += s.errors;
        voicevoxRequests += s.voicevoxRequests;
        chibiRequests += s.chibiRequests;
        openjtalkRequests += s.openjtalkRequests;

        if (s.requests > peakRequests) {
            peakRequests = s.requests;
            peakSlotLabel = label;
        }
        if (s.peakActiveVcs > peakActiveVcs) {
            peakActiveVcs = s.peakActiveVcs;
        }
        const weight = s.synthesizedRequests > 0 ? s.synthesizedRequests : Math.max(1, s.errors);
        if (s.p50Ms !== null && Number.isFinite(s.p50Ms)) {
            p50Sum += s.p50Ms * weight;
            p50Weight += weight;
        }
        if (s.p95Ms !== null && Number.isFinite(s.p95Ms)) {
            if (peakP95Ms === null || s.p95Ms > peakP95Ms) {
                peakP95Ms = s.p95Ms;
                peakP95SlotLabel = label;
            }
        }
        if (s.rtf !== null && Number.isFinite(s.rtf) && s.rtf > 0) {
            rtfSum += s.rtf * weight;
            rtfWeight += weight;
        }
    }

    return {
        totalRequests,
        cacheHits,
        synthesized,
        errors,
        cacheHitRate: totalRequests > 0 ? cacheHits / totalRequests : 0,
        errorRate: totalRequests > 0 ? errors / totalRequests : 0,
        peakRequests,
        peakSlotLabel,
        peakActiveVcs,
        weightedP50Ms: p50Weight > 0 ? Math.round(p50Sum / p50Weight) : null,
        peakP95Ms,
        peakP95SlotLabel,
        weightedRtf: rtfWeight > 0 ? Math.round((rtfSum / rtfWeight) * 100) / 100 : null,
        voicevoxRequests,
        chibiRequests,
        openjtalkRequests,
        slotUnitSuffix: slotUnitSuffixForUsageRange(range),
    };
}

export interface CoreChartInsights {
    hasData: boolean;
    avgCpu: number | null;
    peakCpu: number | null;
    avgMemGb: number | null;
    peakMemGb: number | null;
    memoryUnit: "MB" | "GB";
    memoryDisplayValues: Array<number | null>;
    cpuUsdMoValues: Array<number | null>;
    memUsdMoValues: Array<number | null>;
    totalUsdMoValues: Array<number | null>;
    avgCpuUsdMo: number | null;
    avgMemUsdMo: number | null;
    avgTotalUsdMo: number | null;
    peakTotalUsdMo: number | null;
    memCostSharePct: number | null;
    cpuCostSharePct: number | null;
}

export function resolveMemoryDisplayUnit(peakMemGb: number | null): "MB" | "GB" {
    if (peakMemGb === null || !Number.isFinite(peakMemGb) || peakMemGb < 1) {
        return "MB";
    }
    return "GB";
}

export function formatMemoryAmountFromGb(gb: number, preferredUnit?: "MB" | "GB"): string {
    if (!Number.isFinite(gb) || gb <= 0) {
        return preferredUnit === "GB" ? "0.00 GB" : "0 MB";
    }
    const unit = preferredUnit ?? (gb < 1 ? "MB" : "GB");
    if (unit === "MB") {
        return `${Math.round(gb * 1024).toLocaleString("en-US")} MB`;
    }
    return `${gb.toFixed(2)} GB`;
}

function roundUsd4(v: number): number {
    return Math.round(v * 10_000) / 10_000;
}

export function computeCoreChartInsights(
    merged: MergedDualSeries,
    cycleDays = 30,
): CoreChartInsights {
    const safeCycleDays = Number.isFinite(cycleDays) && cycleDays > 0 ? cycleDays : 30;
    const cycleScale = safeCycleDays / 30;
    const cpuRate = RAILWAY_MONTHLY_USD_PER_VCPU * cycleScale;
    const memRate = RAILWAY_MONTHLY_USD_PER_GB * cycleScale;

    let cpuSum = 0;
    let cpuCount = 0;
    let peakCpu: number | null = null;
    let memSum = 0;
    let memCount = 0;
    let peakMemGb: number | null = null;

    const len = merged.timestamps.length;
    const safeCpuValues: Array<number | null> = Array.from({ length: len }, () => null);
    const safeMemValues: Array<number | null> = Array.from({ length: len }, () => null);
    const cpuUsdMoValues: Array<number | null> = Array.from({ length: len }, () => null);
    const memUsdMoValues: Array<number | null> = Array.from({ length: len }, () => null);
    const totalUsdMoValues: Array<number | null> = Array.from({ length: len }, () => null);

    for (let i = 0; i < len; i++) {
        const rawCpu = merged.leftValues[i];
        const rawMem = merged.rightValues[i];
        const cpu =
            typeof rawCpu === "number" && Number.isFinite(rawCpu) ? Math.max(0, rawCpu) : null;
        const mem =
            typeof rawMem === "number" && Number.isFinite(rawMem) ? Math.max(0, rawMem) : null;

        safeCpuValues[i] = cpu;
        safeMemValues[i] = mem;

        if (cpu !== null) {
            cpuSum += cpu;
            cpuCount++;
            peakCpu = peakCpu === null ? cpu : Math.max(peakCpu, cpu);
            cpuUsdMoValues[i] = roundUsd4(cpu * cpuRate);
        }
        if (mem !== null) {
            memSum += mem;
            memCount++;
            peakMemGb = peakMemGb === null ? mem : Math.max(peakMemGb, mem);
            memUsdMoValues[i] = roundUsd4(mem * memRate);
        }
    }

    // When both CPU and Memory series have data, only emit a combined Total ($/mo) point
    // when both readings are present so cross-series jitter boundaries never draw artificial dips.
    const hasBothSeries = cpuCount > 0 && memCount > 0;
    let peakTotalUsdMo: number | null = null;
    for (let i = 0; i < len; i++) {
        const cpu = safeCpuValues[i] ?? null;
        const mem = safeMemValues[i] ?? null;
        const eligible = hasBothSeries
            ? cpu !== null && mem !== null
            : cpu !== null || mem !== null;
        if (!eligible) {
            continue;
        }
        const total = roundUsd4((cpu ?? 0) * cpuRate + (mem ?? 0) * memRate);
        totalUsdMoValues[i] = total;
        peakTotalUsdMo = peakTotalUsdMo === null ? total : Math.max(peakTotalUsdMo, total);
    }

    const avgCpu = cpuCount > 0 ? cpuSum / cpuCount : null;
    const avgMemGb = memCount > 0 ? memSum / memCount : null;
    const memoryUnit = resolveMemoryDisplayUnit(peakMemGb);
    const memoryDisplayValues = safeMemValues.map((v) => {
        if (v === null) {
            return null;
        }
        return memoryUnit === "MB" ? Math.round(v * 1024) : v;
    });

    const avgCpuUsdMo = avgCpu !== null ? roundUsd4(avgCpu * cpuRate) : null;
    const avgMemUsdMo = avgMemGb !== null ? roundUsd4(avgMemGb * memRate) : null;
    const avgTotalUsdMo =
        avgCpuUsdMo !== null || avgMemUsdMo !== null
            ? roundUsd4((avgCpu ?? 0) * cpuRate + (avgMemGb ?? 0) * memRate)
            : null;

    let memCostSharePct: number | null = null;
    let cpuCostSharePct: number | null = null;
    const rawTotal = (avgCpu ?? 0) * cpuRate + (avgMemGb ?? 0) * memRate;
    if (rawTotal > 0) {
        memCostSharePct = Math.round((((avgMemGb ?? 0) * memRate) / rawTotal) * 100);
        cpuCostSharePct = Math.max(0, 100 - memCostSharePct);
    }

    return {
        hasData: cpuCount > 0 || memCount > 0,
        avgCpu,
        peakCpu,
        avgMemGb,
        peakMemGb,
        memoryUnit,
        memoryDisplayValues,
        cpuUsdMoValues,
        memUsdMoValues,
        totalUsdMoValues,
        avgCpuUsdMo,
        avgMemUsdMo,
        avgTotalUsdMo,
        peakTotalUsdMo,
        memCostSharePct,
        cpuCostSharePct,
    };
}

export interface WebChartInsights {
    hasData: boolean;
    totalRequests: number;
    peakRequests: number;
    totalErrors: number;
    errorRate: number;
    avgCpuP50Ms: number | null;
    peakCpuP50Ms: number | null;
    avgCpuP99Ms: number | null;
    peakCpuP99Ms: number | null;
    hasP99: boolean;
    slotUnitSuffix: string;
}

export function slotUnitSuffixForCostRange(range: CostRange): string {
    switch (range) {
        case "1h":
            return "/min";
        case "6h":
            return "/5m";
        case "24h":
        case "3d":
        case "7d":
            return "/h";
        case "30d":
            return "/d";
    }
}

export function computeWebChartInsights(
    aligned: AlignedCloudflareSeries,
    range: CostRange,
): WebChartInsights {
    let totalRequests = 0;
    let peakRequests = 0;
    let totalErrors = 0;
    let p50WeightedSum = 0;
    let p50Weight = 0;
    let peakCpuP50Ms: number | null = null;
    let p99WeightedSum = 0;
    let p99Weight = 0;
    let peakCpuP99Ms: number | null = null;
    let sampleCount = 0;

    for (let i = 0; i < aligned.timestamps.length; i++) {
        const req = aligned.requests[i];
        const err = aligned.errors[i];
        const p50 = aligned.cpuP50Ms[i];
        const p99 = aligned.cpuP99Ms[i];
        if (req === null && p50 === null && p99 === null) {
            continue;
        }
        sampleCount++;
        const safeReq = typeof req === "number" && Number.isFinite(req) ? Math.max(0, req) : 0;
        const safeErr = typeof err === "number" && Number.isFinite(err) ? Math.max(0, err) : 0;
        totalRequests += safeReq;
        if (safeReq > peakRequests) {
            peakRequests = safeReq;
        }
        totalErrors += safeErr;

        const weight = safeReq > 0 ? safeReq : 1;
        if (typeof p50 === "number" && Number.isFinite(p50) && (safeReq > 0 || p50 > 0)) {
            p50WeightedSum += p50 * weight;
            p50Weight += weight;
            peakCpuP50Ms = peakCpuP50Ms === null ? p50 : Math.max(peakCpuP50Ms, p50);
        }
        if (typeof p99 === "number" && Number.isFinite(p99) && (safeReq > 0 || p99 > 0)) {
            p99WeightedSum += p99 * weight;
            p99Weight += weight;
            peakCpuP99Ms = peakCpuP99Ms === null ? p99 : Math.max(peakCpuP99Ms, p99);
        }
    }

    return {
        hasData: sampleCount > 0,
        totalRequests,
        peakRequests,
        totalErrors,
        errorRate: totalRequests > 0 ? totalErrors / totalRequests : 0,
        avgCpuP50Ms: p50Weight > 0 ? Math.round((p50WeightedSum / p50Weight) * 100) / 100 : null,
        peakCpuP50Ms,
        avgCpuP99Ms: p99Weight > 0 ? Math.round((p99WeightedSum / p99Weight) * 100) / 100 : null,
        peakCpuP99Ms,
        hasP99: aligned.hasP99 && peakCpuP99Ms !== null,
        slotUnitSuffix: slotUnitSuffixForCostRange(range),
    };
}

export interface ActivityHeatmapStats {
    totalRequests: number;
    activeDays: number;
    dailyAvgRequests: number;
    totalVcSeconds: number;
    totalAudioMs: number;
    totalErrors: number;
    maxMetricValue: number;
    peakDay: DailyActivityItem | null;
}

export function activityMetricValue(
    item: Pick<DailyActivityItem, "requests" | "active_vc_seconds" | "active_guilds">,
    metric: ActivityHeatmapMetric,
): number {
    switch (metric) {
        case "vc":
            return Math.max(0, item.active_vc_seconds);
        case "guilds":
            return Math.max(0, item.active_guilds);
        default:
            return Math.max(0, item.requests);
    }
}

export function computeActivityHeatmapStats(
    activity: AdminDailyActivityResponse | null,
    metric: ActivityHeatmapMetric,
): ActivityHeatmapStats {
    if (!activity) {
        return {
            totalRequests: 0,
            activeDays: 0,
            dailyAvgRequests: 0,
            totalVcSeconds: 0,
            totalAudioMs: 0,
            totalErrors: 0,
            maxMetricValue: 0,
            peakDay: null,
        };
    }

    let totalVcSeconds = 0;
    let totalAudioMs = 0;
    let totalErrors = 0;
    let maxMetricValue = 0;
    let peakDay: DailyActivityItem | null = null;

    for (const item of activity.items) {
        totalVcSeconds += Math.max(0, item.active_vc_seconds);
        totalAudioMs += Math.max(0, item.audio_ms_sum);
        totalErrors += Math.max(0, item.errors);
        const val = activityMetricValue(item, metric);
        if (val > maxMetricValue) {
            maxMetricValue = val;
            peakDay = item;
        }
    }

    const totalRequests = Math.max(0, activity.total_requests);
    const activeDays = Math.max(0, activity.active_days);

    return {
        totalRequests,
        activeDays,
        dailyAvgRequests: activeDays > 0 ? Math.round(totalRequests / activeDays) : 0,
        totalVcSeconds,
        totalAudioMs,
        totalErrors,
        maxMetricValue,
        peakDay,
    };
}

export interface HeatmapCell {
    day: string;
    col: number;
    row: number;
    level: 0 | 1 | 2 | 3 | 4;
    requests: number;
    cacheHits: number;
    errors: number;
    audioMsSum: number;
    activeVcSeconds: number;
    activeGuilds: number;
    inFuture: boolean;
}

export interface ActivityHeatmapCalendar {
    weeks: number;
    cells: HeatmapCell[];
    cellLookup: Map<string, HeatmapCell>;
    monthLabels: Array<{ col: number; label: string }>;
}

function isoDayUtc(d: Date): string {
    return d.toISOString().slice(0, 10);
}

function intensityLevel(value: number, maxValue: number): 0 | 1 | 2 | 3 | 4 {
    if (value <= 0) {
        return 0;
    }
    if (maxValue <= 4) {
        return Math.min(4, Math.max(1, Math.round(value))) as 1 | 2 | 3 | 4;
    }
    const ratio = Math.sqrt(value / maxValue);
    if (ratio <= 0.28) {
        return 1;
    }
    if (ratio <= 0.54) {
        return 2;
    }
    if (ratio <= 0.78) {
        return 3;
    }
    return 4;
}

function resolveReferenceDateUtc(activity: AdminDailyActivityResponse | null): Date | null {
    if (!activity) {
        return null;
    }
    if (activity.timestamp) {
        const parsed = new Date(activity.timestamp);
        if (!Number.isNaN(parsed.getTime())) {
            return new Date(
                Date.UTC(parsed.getUTCFullYear(), parsed.getUTCMonth(), parsed.getUTCDate()),
            );
        }
    }
    let latestDayMs = Number.NaN;
    for (const item of activity.items) {
        const ms = Date.parse(`${item.day}T00:00:00Z`);
        if (Number.isFinite(ms) && (!Number.isFinite(latestDayMs) || ms > latestDayMs)) {
            latestDayMs = ms;
        }
    }
    return Number.isFinite(latestDayMs) ? new Date(latestDayMs) : null;
}

export function buildActivityHeatmapCalendar(
    activity: AdminDailyActivityResponse | null,
    metric: ActivityHeatmapMetric,
    spanDays: number,
    maxMetricValue: number,
): ActivityHeatmapCalendar {
    const itemsMap = new Map<string, DailyActivityItem>();
    for (const item of activity?.items ?? []) {
        itemsMap.set(item.day, item);
    }

    const todayUtc = resolveReferenceDateUtc(activity);
    if (!todayUtc) {
        return {
            weeks: 0,
            cells: [],
            cellLookup: new Map<string, HeatmapCell>(),
            monthLabels: [],
        };
    }

    const todayMs = todayUtc.getTime();
    const rawStart = new Date(todayUtc);
    rawStart.setUTCDate(rawStart.getUTCDate() - (spanDays - 1));
    // Align first column to Sunday so every column is a clean Sun-Sat week.
    const startUtc = new Date(rawStart);
    startUtc.setUTCDate(startUtc.getUTCDate() - startUtc.getUTCDay());

    const endUtc = new Date(todayUtc);
    endUtc.setUTCDate(endUtc.getUTCDate() + (6 - endUtc.getUTCDay()));

    const maxMetric =
        metric === "requests"
            ? Math.max(maxMetricValue, activity?.max_requests ?? 0)
            : maxMetricValue;

    const cells: HeatmapCell[] = [];
    const cellLookup = new Map<string, HeatmapCell>();
    const monthLabels: Array<{ col: number; label: string }> = [];

    const cursor = new Date(startUtc);
    let col = 0;
    let lastMonth = -1;
    let lastMonthCol = -4;

    while (cursor.getTime() <= endUtc.getTime()) {
        for (let row = 0; row < 7; row++) {
            const d = new Date(cursor);
            const dayStr = isoDayUtc(d);
            const inFuture = d.getTime() > todayMs;
            const month = d.getUTCMonth();

            if (row === 0 && !inFuture && month !== lastMonth) {
                if (col - lastMonthCol >= 3) {
                    monthLabels.push({
                        col,
                        label: formatShortMonthUtc(dayStr),
                    });
                    lastMonthCol = col;
                }
                lastMonth = month;
            }

            const rec = itemsMap.get(dayStr);
            const requests = rec?.requests ?? 0;
            const activeVcSeconds = rec?.active_vc_seconds ?? 0;
            const activeGuilds = rec?.active_guilds ?? 0;
            const metricVal = activityMetricValue(
                {
                    requests,
                    active_vc_seconds: activeVcSeconds,
                    active_guilds: activeGuilds,
                },
                metric,
            );
            const cell: HeatmapCell = {
                day: dayStr,
                col,
                row,
                level: inFuture ? 0 : intensityLevel(metricVal, maxMetric),
                requests,
                cacheHits: rec?.cache_hits ?? 0,
                errors: rec?.errors ?? 0,
                audioMsSum: rec?.audio_ms_sum ?? 0,
                activeVcSeconds,
                activeGuilds,
                inFuture,
            };
            cells.push(cell);
            if (!inFuture) {
                cellLookup.set(`${col}:${row}`, cell);
            }
            cursor.setUTCDate(cursor.getUTCDate() + 1);
        }
        col++;
    }

    return {
        weeks: col,
        cells,
        cellLookup,
        monthLabels,
    };
}
