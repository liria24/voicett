import { describe, expect, test } from "vitest";

import { buildDailyCostChartModel } from "../app/utils/cost-view-models";
import type { CloudflareCostSnapshot } from "../shared/types/cloudflare";
import type { RailwayCostSnapshot } from "../shared/types/railway";
import {
    computeBurnPaceSummary,
    computeCoreCostDrivers,
    computeQuotaPeakSummary,
    countRecentDeployments,
} from "../shared/utils/cost-summary";

function makeCore(overrides: Partial<RailwayCostSnapshot> = {}): RailwayCostSnapshot {
    return {
        configured: true,
        available: true,
        fetched_at: "2026-12-25T00:00:00Z",
        cached: false,
        range: "24h",
        base_plan_usd: 5,
        metered_monthly_usd: 0.3,
        metered_cycle_usd: 0.05,
        overage_monthly_usd: 0,
        overage_cycle_usd: 0,
        estimated_monthly_usd: 5,
        current_cycle_usd: 5,
        billing: {
            plan: "HOBBY",
            base_plan_usd: 5,
            included_credit_usd: 5,
            cycle_start: "2026-11-30T00:00:00Z",
            cycle_end: "2026-12-31T00:00:00Z",
            cycle_days: 30,
            project_created_at: "2026-10-01T00:00:00Z",
            observed_hours: 168,
            cycle_forecast_usd: 5,
            metered_cycle_forecast_usd: 0.3,
            metered_24h_usd: 0.01,
            daily_burn_24h_usd: 0.01,
            daily_burn_7d_usd: 0.01,
            observed_24h_hours: 24,
        },
        breakdown: [],
        metrics: [],
        volume: null,
        latest_deployment: null,
        ...overrides,
    };
}

function makeWeb(overrides: Partial<CloudflareCostSnapshot> = {}): CloudflareCostSnapshot {
    return {
        configured: true,
        available: true,
        fetched_at: "2026-12-25T00:00:00Z",
        cached: false,
        range: "24h",
        plan: "paid",
        script_name: "voicett-web",
        estimated_monthly_usd: 5,
        current_cycle_usd: 5,
        base_plan_usd: 5,
        overage_monthly_usd: 0,
        overage_cycle_usd: 0,
        breakdown: [
            {
                key: "base_plan",
                label: "Base plan",
                current_value: 1,
                display_usage: "Active",
                included_quota: "Monthly subscription",
                estimated_usd: 5,
            },
            {
                key: "workers_requests",
                label: "Edge requests",
                current_value: 50_000,
                display_usage: "50K reqs",
                included_quota: "10M / mo",
                estimated_usd: 0,
                usage_ratio: 0.005,
            },
            {
                key: "d1_rows_written",
                label: "Database writes",
                current_value: 100_000,
                display_usage: "100K rows",
                included_quota: "50M / mo",
                estimated_usd: 0,
                usage_ratio: 0.002,
            },
        ],
        worker_summary: null,
        d1: null,
        metrics: [],
        deployments: [],
        latest_deployment: null,
        ...overrides,
    };
}

describe("cost-summary", () => {
    test("reports Baseline building when observed_hours < 48", () => {
        const core = makeCore({
            billing: {
                ...makeCore().billing!,
                observed_hours: 24,
                daily_burn_24h_usd: 0.2,
                daily_burn_7d_usd: 0.05,
            },
        });
        const res = computeBurnPaceSummary(core);
        expect(res?.meta).toBe("Baseline building");
        expect(res?.statusDot).toBe("idle");
    });

    test("suppresses tiny low-spend variance as Steady below $1/mo absolute delta floor", () => {
        const core = makeCore({
            billing: {
                ...makeCore().billing!,
                observed_hours: 168,
                daily_burn_24h_usd: 0.02,
                daily_burn_7d_usd: 0.009,
            },
        });
        const res = computeBurnPaceSummary(core);
        expect(res?.meta).toBe("Steady");
        expect(res?.statusDot).toBe("online");
    });

    test("flags warn (+50% & >= $1/mo) and error (+100% & >= $1/mo) burn spikes", () => {
        const warnCore = makeCore({
            billing: {
                ...makeCore().billing!,
                cycle_days: 30,
                observed_hours: 168,
                daily_burn_24h_usd: 0.16,
                daily_burn_7d_usd: 0.1,
            },
        });
        const warnRes = computeBurnPaceSummary(warnCore);
        expect(warnRes?.statusDot).toBe("warn");
        expect(warnRes?.meta).toBe("+60% vs 7d");

        const errCore = makeCore({
            billing: {
                ...makeCore().billing!,
                cycle_days: 30,
                observed_hours: 168,
                daily_burn_24h_usd: 0.25,
                daily_burn_7d_usd: 0.1,
            },
        });
        const errRes = computeBurnPaceSummary(errCore);
        expect(errRes?.statusDot).toBe("error");
        expect(errRes?.meta).toBe("+150% vs 7d");
    });

    test("computes Quota peak across Core credit and Cloudflare quotas with 85%/100% thresholds", () => {
        const quiet = computeQuotaPeakSummary(makeCore(), makeWeb());
        expect(quiet?.valueText).toBe("6%");
        expect(quiet?.meta).toBe("Core credit");
        expect(quiet?.detail).toBe("Core credit 6% · Web peak <1%");
        expect(quiet?.statusDot).toBe("online");

        const webBottleneck = computeQuotaPeakSummary(
            makeCore(),
            makeWeb({
                breakdown: [
                    {
                        key: "d1_rows_written",
                        label: "Database writes",
                        current_value: 44_000_000,
                        display_usage: "44M rows",
                        included_quota: "50M / mo",
                        estimated_usd: 0,
                        usage_ratio: 0.88,
                    },
                ],
            }),
        );
        expect(webBottleneck?.valueText).toBe("88%");
        expect(webBottleneck?.meta).toBe("D1 writes");
        expect(webBottleneck?.statusDot).toBe("warn");
    });

    test("computeCoreCostDrivers sorts metered resources by cost and omits zero-spend rows", () => {
        const result = computeCoreCostDrivers([
            {
                measurement: "CPU_USAGE",
                label: "vCPU",
                estimated_usd: 0.6,
                current_value: 100,
                unit: "vCPU·min",
            },
            {
                measurement: "MEMORY_USAGE_GB",
                label: "Memory",
                estimated_usd: 1.8,
                current_value: 500,
                unit: "GB·min",
            },
            {
                measurement: "NETWORK_TX_GB",
                label: "Network egress",
                estimated_usd: 0,
                current_value: 0,
                unit: "GB",
            },
        ]);

        expect(result.totalUsd).toBeCloseTo(2.4, 6);
        expect(result.drivers.length).toBe(2);
        expect(result.drivers[0]?.measurement).toBe("MEMORY_USAGE_GB");
        expect(result.drivers[0]?.sharePct).toBe(75);
        expect(result.drivers[0]?.shareLabel).toBe("75%");
        expect(result.drivers[0]?.color).toBe("var(--chart-secondary)");
        expect(result.drivers[1]?.measurement).toBe("CPU_USAGE");
        expect(result.drivers[1]?.sharePct).toBe(25);

        // Largest-remainder rounding sums 3 equal drivers cleanly to 100%,
        // and tiny positive drivers (< 0.5%) display "<1%" instead of "0%".
        const threeWay = computeCoreCostDrivers([
            {
                measurement: "MEMORY_USAGE_GB",
                label: "Memory",
                estimated_usd: 1,
                current_value: 1,
                unit: "GB·min",
            },
            {
                measurement: "CPU_USAGE",
                label: "vCPU",
                estimated_usd: 1,
                current_value: 1,
                unit: "vCPU·min",
            },
            {
                measurement: "DISK_USAGE_GB",
                label: "Volume",
                estimated_usd: 1,
                current_value: 1,
                unit: "GB·min",
            },
        ]);
        expect(threeWay.drivers.reduce((s, d) => s + d.sharePct, 0)).toBe(100);

        const withTiny = computeCoreCostDrivers([
            {
                measurement: "MEMORY_USAGE_GB",
                label: "Memory",
                estimated_usd: 4.0,
                current_value: 1,
                unit: "GB·min",
            },
            {
                measurement: "NETWORK_TX_GB",
                label: "Network egress",
                estimated_usd: 0.01,
                current_value: 0.2,
                unit: "GB",
            },
        ]);
        expect(withTiny.drivers[1]?.shareLabel).toBe("<1%");

        // Tie-break around 0.6% never renders "0%" for positive drivers.
        const tieSmall = computeCoreCostDrivers([
            {
                measurement: "MEMORY_USAGE_GB",
                label: "Memory",
                estimated_usd: 98.8,
                current_value: 1,
                unit: "GB·min",
            },
            {
                measurement: "CPU_USAGE",
                label: "vCPU",
                estimated_usd: 0.6,
                current_value: 1,
                unit: "vCPU·min",
            },
            {
                measurement: "DISK_USAGE_GB",
                label: "Volume",
                estimated_usd: 0.6,
                current_value: 1,
                unit: "GB·min",
            },
        ]);
        expect(tieSmall.drivers.every((d) => d.shareLabel !== "0%")).toBe(true);
    });

    test("countRecentDeployments anchors to snapshot timestamp, respects 30d boundary and clock skew, and ignores invalid dates", () => {
        const refIso = "2026-12-27T00:00:00Z";
        const deploys = [
            // Exactly 30d prior -> included
            { created_at: "2026-11-27T00:00:00Z" },
            // 1s outside 30d window -> excluded
            { created_at: "2026-11-26T23:59:59Z" },
            // Slight positive clock skew (30s ahead) -> included
            { created_at: "2026-12-27T00:00:30Z" },
            // Far future timestamp (>60s ahead) -> excluded
            { created_at: "2026-12-27T00:05:00Z" },
            // Invalid timestamp -> excluded
            { created_at: "not-a-date" },
            // Normal recent deploy -> included
            { created_at: "2026-12-20T12:00:00Z" },
        ];

        expect(countRecentDeployments(deploys, refIso)).toBe(3);
        expect(countRecentDeployments([], refIso)).toBe(0);
        expect(countRecentDeployments(deploys, undefined)).toBe(0);
        expect(countRecentDeployments(deploys, "invalid")).toBe(0);
    });

    test("buildDailyCostChartModel computes 30d KPIs, Today marker, and daily credit pace tones", () => {
        const emptyModel = buildDailyCostChartModel({ core: null, pending: true });
        expect(emptyModel.labels).toEqual([]);
        expect(emptyModel.series).toEqual([]);
        expect(emptyModel.kpis).toEqual([]);
        expect(emptyModel.pending).toBe(true);
        expect(emptyModel.creditPaceLabel).toBeNull();

        // $5 credit / 30 days = $0.1667/day pace -> warn >= 85% ($0.1417), error >= 100% ($0.1667).
        const core = makeCore({
            fetched_at: "2026-12-29T10:00:00Z",
            daily_costs: [
                {
                    day: "2026-12-26",
                    cpu_usd: 0,
                    memory_usd: 0,
                    disk_usd: 0,
                    egress_usd: 0,
                    total_usd: 0,
                },
                {
                    day: "2026-12-27",
                    cpu_usd: 0.03,
                    memory_usd: 0.12,
                    disk_usd: 0.005,
                    egress_usd: 0,
                    total_usd: 0.155, // 93% of $0.1667 -> warn
                },
                {
                    day: "2026-12-28",
                    cpu_usd: 0.05,
                    memory_usd: 0.15,
                    disk_usd: 0.005,
                    egress_usd: 0.005,
                    total_usd: 0.21, // 126% of $0.1667 -> error (Peak day, 71% Memory)
                },
                {
                    day: "2026-12-29",
                    cpu_usd: 0.01,
                    memory_usd: 0.04,
                    disk_usd: 0.002,
                    egress_usd: 0,
                    total_usd: 0.052, // Today · In progress
                },
            ],
        });

        const model = buildDailyCostChartModel({ core, pending: false });
        expect(model.subtitle).toBe("30d · UTC · Core metered");
        expect(model.creditPaceLabel).toBe("Included credit pace $0.17/day");
        expect(model.series.map((s) => s.id)).toEqual(["cpu", "memory", "disk", "egress"]);
        expect(model.tooltipLabels[2]).toBe("Dec 28, 2026 (UTC)");
        expect(model.tooltipLabels[3]).toBe("Dec 29, 2026 (UTC) · Today");

        // Footnotes & warning/error tones
        expect(model.tooltipFootnotes[0]).toBeNull();
        expect(model.tooltipFootnotes[1]?.[0]?.tone).toBe("warn");
        expect(model.tooltipFootnotes[2]?.[0]?.tone).toBe("error");
        expect(model.tooltipFootnotes[3]?.[0]?.value).toContain("In progress");
        expect(model.tooltipFootnotes[3]?.[0]?.tone).toBeUndefined();

        // KPIs: total = 0.417, 3 active days -> avg = 0.139/day, peak = $0.21
        expect(model.kpis).toHaveLength(3);
        expect(model.kpis[0]).toMatchObject({
            id: "daily_total",
            label: "30d metered",
            value: "$0.42",
            sub: "3 active days",
        });
        expect(model.kpis[1]).toMatchObject({
            id: "daily_avg",
            label: "Daily avg",
            value: "$0.14/day",
        });
        expect(model.kpis[2]).toMatchObject({
            id: "daily_peak",
            label: "Peak day",
            value: "$0.21",
            sub: "Dec 28 · 71% Memory",
        });
    });
});
