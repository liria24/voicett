import { describe, expect, test } from "vitest";

import type { AdminDailyActivityResponse, AdminTimeSeriesResponse } from "../shared/types/voicett";
import {
    computeActivityHeatmapStats,
    computeCoreChartInsights,
    computeUsageRangeSummary,
    computeWebChartInsights,
    formatMemoryAmountFromGb,
    resolveMemoryDisplayUnit,
} from "../shared/utils/chart-insights";
import { alignCloudflareMetricSeries } from "../shared/utils/chart-markers";
import { buildContiguousTelemetryGrid } from "../shared/utils/timeseries-grid";

describe("chart-insights helpers", () => {
    test("computeUsageRangeSummary computes totals, weighted P50/RTF, peak slot, VCs, and error rate", () => {
        const resp: AdminTimeSeriesResponse = {
            timestamp: "2026-12-26T12:30:00Z",
            range: "24h",
            buckets: [
                {
                    window_start: Math.floor(Date.parse("2026-12-26T10:00:00Z") / 1000),
                    window_seconds: 3600,
                    requests: 30,
                    cache_hits: 10,
                    cache_hit_rate: 1 / 3,
                    errors: 0,
                    rtf: 0.2,
                    p50_ms: 100,
                    p95_ms: 260,
                    peak_active_vcs: 2,
                    peak_parent_rss_mb: 34,
                    peak_voicevox_rss_mb: 210,
                    peak_ojt_rss_mb: 0,
                    voicevox_requests: 24,
                    chibi_requests: 6,
                    openjtalk_requests: 0,
                },
                {
                    window_start: Math.floor(Date.parse("2026-12-26T12:00:00Z") / 1000),
                    window_seconds: 3600,
                    requests: 70,
                    cache_hits: 25,
                    cache_hit_rate: 25 / 70,
                    errors: 5,
                    rtf: 0.35,
                    p50_ms: 200,
                    p95_ms: 520,
                    peak_active_vcs: 4,
                    peak_parent_rss_mb: 40,
                    peak_voicevox_rss_mb: 310,
                    peak_ojt_rss_mb: 0,
                    voicevox_requests: 50,
                    chibi_requests: 15,
                    openjtalk_requests: 5,
                },
            ],
        };

        const grid = buildContiguousTelemetryGrid(resp, "24h", "UTC");
        const summary = computeUsageRangeSummary(grid, "24h");

        expect(summary.totalRequests).toBe(100);
        expect(summary.cacheHits).toBe(35);
        expect(summary.errors).toBe(5);
        expect(summary.synthesized).toBe(60);
        expect(summary.cacheHitRate).toBeCloseTo(0.35, 6);
        expect(summary.errorRate).toBeCloseTo(0.05, 6);
        expect(summary.peakRequests).toBe(70);
        expect(summary.peakSlotLabel).toBe("12:00");
        expect(summary.slotUnitSuffix).toBe("/h");
        expect(summary.peakActiveVcs).toBe(4);
        // Weighted P50: (100*20 + 200*40) / 60 = 166.67 -> 167
        expect(summary.weightedP50Ms).toBe(167);
        expect(summary.peakP95Ms).toBe(520);
        expect(summary.peakP95SlotLabel).toBe("12:00");
        // Weighted RTF: (0.2*20 + 0.35*40) / 60 = 0.30
        expect(summary.weightedRtf).toBeCloseTo(0.3, 2);
        expect(summary.voicevoxRequests).toBe(74);
        expect(summary.chibiRequests).toBe(21);
        expect(summary.openjtalkRequests).toBe(5);
    });

    test("computeCoreChartInsights selects MB below 1 GB, GB at >= 1 GB, and computes $/mo pace", () => {
        expect(resolveMemoryDisplayUnit(0.45)).toBe("MB");
        expect(resolveMemoryDisplayUnit(1.0)).toBe("GB");
        expect(formatMemoryAmountFromGb(0.25, "MB")).toBe("256 MB");
        expect(formatMemoryAmountFromGb(1.25, "GB")).toBe("1.25 GB");

        const smallMem = computeCoreChartInsights(
            {
                timestamps: [1000, 1900, 2800],
                leftValues: [0.05, null, 0.15],
                rightValues: [0.2, null, 0.4],
            },
            30,
        );

        expect(smallMem.hasData).toBe(true);
        expect(smallMem.memoryUnit).toBe("MB");
        expect(smallMem.avgCpu).toBeCloseTo(0.1, 6);
        expect(smallMem.peakCpu).toBeCloseTo(0.15, 6);
        expect(smallMem.avgMemGb).toBeCloseTo(0.3, 6);
        expect(smallMem.peakMemGb).toBeCloseTo(0.4, 6);
        expect(smallMem.memoryDisplayValues).toEqual([205, null, 410]);
        // Avg CPU $20 * 0.1 = $2.00/mo, Avg Mem $10 * 0.3 = $3.00/mo -> $5.00/mo total
        expect(smallMem.avgCpuUsdMo).toBe(2);
        expect(smallMem.avgMemUsdMo).toBe(3);
        expect(smallMem.avgTotalUsdMo).toBe(5);
        expect(smallMem.peakTotalUsdMo).toBe(7); // 0.15*20 + 0.4*10
        expect(smallMem.memCostSharePct).toBe(60);
        expect(smallMem.cpuCostSharePct).toBe(40);

        const largeMem = computeCoreChartInsights(
            {
                timestamps: [1000, 1900],
                leftValues: [0.2, 0.4],
                rightValues: [0.8, 1.5],
            },
            30,
        );
        expect(largeMem.memoryUnit).toBe("GB");
        expect(largeMem.memoryDisplayValues).toEqual([0.8, 1.5]);
    });

    test("computeWebChartInsights aggregates requests, errors, P50, and optional P99", () => {
        const alignedWithP99 = alignCloudflareMetricSeries([
            { ts: 1000, requests: 100, errors: 0, cpu_p50_ms: 1.5, cpu_p99_ms: 8.2 },
            { ts: 4600, requests: 300, errors: 4, cpu_p50_ms: 2.5, cpu_p99_ms: 14.6 },
        ]);
        const ins = computeWebChartInsights(alignedWithP99, "24h");
        expect(ins.hasData).toBe(true);
        expect(ins.totalRequests).toBe(400);
        expect(ins.peakRequests).toBe(300);
        expect(ins.totalErrors).toBe(4);
        expect(ins.errorRate).toBeCloseTo(0.01, 6);
        // Weighted P50: (1.5*100 + 2.5*300)/400 = 2.25
        expect(ins.avgCpuP50Ms).toBeCloseTo(2.25, 2);
        expect(ins.peakCpuP50Ms).toBe(2.5);
        expect(ins.peakCpuP99Ms).toBe(14.6);
        expect(ins.hasP99).toBe(true);
        expect(ins.slotUnitSuffix).toBe("/h");

        const alignedLegacy = alignCloudflareMetricSeries([
            { ts: 1000, requests: 50, errors: 0, cpu_p50_ms: 2.0 },
        ]);
        const legacyIns = computeWebChartInsights(alignedLegacy, "1h");
        expect(legacyIns.hasP99).toBe(false);
        expect(legacyIns.peakCpuP99Ms).toBeNull();
        expect(legacyIns.slotUnitSuffix).toBe("/min");
    });

    test("computeActivityHeatmapStats resolves metric-specific peaks and totals", () => {
        const activity: AdminDailyActivityResponse = {
            timestamp: "2026-12-26T00:00:00Z",
            days: 365,
            total_requests: 350,
            active_days: 2,
            max_requests: 250,
            items: [
                {
                    day: "2026-12-24",
                    requests: 250,
                    cache_hits: 100,
                    errors: 1,
                    audio_ms_sum: 600_000,
                    active_vc_seconds: 3_600,
                    active_guilds: 3,
                },
                {
                    day: "2026-12-25",
                    requests: 100,
                    cache_hits: 40,
                    errors: 2,
                    audio_ms_sum: 300_000,
                    active_vc_seconds: 10_800,
                    active_guilds: 7,
                },
            ],
        };

        const byReq = computeActivityHeatmapStats(activity, "requests");
        expect(byReq.dailyAvgRequests).toBe(175);
        expect(byReq.totalVcSeconds).toBe(14_400);
        expect(byReq.totalErrors).toBe(3);
        expect(byReq.peakDay?.day).toBe("2026-12-24");

        const byVc = computeActivityHeatmapStats(activity, "vc");
        expect(byVc.peakDay?.day).toBe("2026-12-25");
        expect(byVc.maxMetricValue).toBe(10_800);

        const byGuilds = computeActivityHeatmapStats(activity, "guilds");
        expect(byGuilds.peakDay?.day).toBe("2026-12-25");
        expect(byGuilds.maxMetricValue).toBe(7);

        const empty = computeActivityHeatmapStats(null, "requests");
        expect(empty.totalRequests).toBe(0);
        expect(empty.peakDay).toBeNull();
    });

    test("computeCoreChartInsights avoids jitter dips, scales cycleDays, and preserves sub-cent precision", () => {
        // Jittered boundary: ts=1000 has CPU only (Memory null), ts=1010 has both.
        const jittered = computeCoreChartInsights(
            {
                timestamps: [1000, 1010, 1900],
                leftValues: [0.0002, 0.0002, 0.0002],
                rightValues: [null, 0.035, 0.035],
            },
            31,
        );
        // Leading jittered point omits combined total so no downward cliff is drawn.
        expect(jittered.totalUsdMoValues[0]).toBeNull();
        expect(jittered.totalUsdMoValues[1]).not.toBeNull();
        // Sub-cent CPU pace: 0.0002 * 20 * (31/30) = 0.004133... -> 0.0041 (not 0.00)
        expect(jittered.avgCpuUsdMo).toBeCloseTo(0.0041, 4);
        expect(jittered.avgMemUsdMo).toBeCloseTo(0.3617, 4);
        expect(jittered.avgTotalUsdMo).toBeCloseTo(0.3658, 4);

        // Single-series fallback when Memory is entirely missing still computes CPU-only total.
        const cpuOnly = computeCoreChartInsights(
            {
                timestamps: [1000, 1900],
                leftValues: [0.1, 0.2],
                rightValues: [null, null],
            },
            30,
        );
        expect(cpuOnly.totalUsdMoValues).toEqual([2, 4]);
        expect(cpuOnly.peakTotalUsdMo).toBe(4);

        const empty = computeCoreChartInsights(
            { timestamps: [], leftValues: [], rightValues: [] },
            30,
        );
        expect(empty.hasData).toBe(false);
        expect(empty.avgTotalUsdMo).toBeNull();
    });

    test("computeUsageRangeSummary handles all-cache-hit grids, error-only synthesis weights, and 7d/30d suffixes", () => {
        const emptySummary = computeUsageRangeSummary(
            buildContiguousTelemetryGrid(null, "30d", "UTC"),
            "30d",
        );
        expect(emptySummary.totalRequests).toBe(0);
        expect(emptySummary.weightedP50Ms).toBeNull();
        expect(emptySummary.weightedRtf).toBeNull();
        expect(emptySummary.slotUnitSuffix).toBe("/d");

        const resp: AdminTimeSeriesResponse = {
            timestamp: "2026-12-26T12:00:00Z",
            range: "7d",
            buckets: [
                {
                    window_start: Math.floor(Date.parse("2026-12-26T06:00:00Z") / 1000),
                    window_seconds: 3600,
                    requests: 101,
                    cache_hits: 100,
                    cache_hit_rate: 100 / 101,
                    errors: 1, // 0 successful synth, 1 error -> should weight by 1, not 101
                    rtf: 0.5,
                    p50_ms: 400,
                    p95_ms: 400,
                    peak_active_vcs: 1,
                    peak_parent_rss_mb: 30,
                    peak_voicevox_rss_mb: 0,
                    peak_ojt_rss_mb: 0,
                    voicevox_requests: 101,
                    chibi_requests: 0,
                    openjtalk_requests: 0,
                },
                {
                    window_start: Math.floor(Date.parse("2026-12-26T09:00:00Z") / 1000),
                    window_seconds: 3600,
                    requests: 99,
                    cache_hits: 0,
                    cache_hit_rate: 0,
                    errors: 0, // 99 syntheses
                    rtf: 0.1,
                    p50_ms: 100,
                    p95_ms: 200,
                    peak_active_vcs: 2,
                    peak_parent_rss_mb: 35,
                    peak_voicevox_rss_mb: 200,
                    peak_ojt_rss_mb: 0,
                    voicevox_requests: 99,
                    chibi_requests: 0,
                    openjtalk_requests: 0,
                },
            ],
        };
        const summary = computeUsageRangeSummary(
            buildContiguousTelemetryGrid(resp, "7d", "UTC"),
            "7d",
        );
        expect(summary.slotUnitSuffix).toBe("/3h");
        // Weighted P50 = (400*1 + 100*99) / 100 = 103 (NOT diluted by 100 cache hits!)
        expect(summary.weightedP50Ms).toBe(103);
    });

    test("computeWebChartInsights ignores zero-request zero-latency idle buckets and maps all cost range suffixes", () => {
        const aligned = alignCloudflareMetricSeries([
            { ts: 1000, requests: 0, errors: 0, cpu_p50_ms: 0, cpu_p99_ms: 0 },
            { ts: 1300, requests: 20, errors: 0, cpu_p50_ms: 2.0, cpu_p99_ms: 10.0 },
        ]);
        const ins6h = computeWebChartInsights(aligned, "6h");
        expect(ins6h.avgCpuP50Ms).toBe(2.0);
        expect(ins6h.avgCpuP99Ms).toBe(10.0);
        expect(ins6h.slotUnitSuffix).toBe("/5m");

        expect(computeWebChartInsights(aligned, "3d").slotUnitSuffix).toBe("/h");
        expect(computeWebChartInsights(aligned, "30d").slotUnitSuffix).toBe("/d");
    });
});
