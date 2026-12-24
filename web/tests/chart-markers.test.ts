import { describe, expect, test } from "vitest";

import { mergeDualMetricSeries, projectEventsToChartMarkers } from "../shared/utils/chart-markers";

describe("Dual-axis chart series merging & deploy vertical markers", () => {
    test("merges differing timestamp arrays and carries forward missing values", () => {
        const merged = mergeDualMetricSeries(
            [
                { ts: 1000, value: 0.2 },
                { ts: 1600, value: 0.5 },
            ],
            [
                { ts: 1000, value: 0.1 },
                { ts: 1300, value: 0.15 },
                { ts: 1600, value: 0.25 },
            ],
        );

        expect(merged.timestamps).toEqual([1000, 1300, 1600]);
        expect(merged.leftValues).toEqual([0.2, 0.2, 0.5]);
        expect(merged.rightValues).toEqual([0.1, 0.15, 0.25]);
    });

    test("inserts null break sentinel across large timestamp discontinuities", () => {
        const merged = mergeDualMetricSeries(
            [
                { ts: 1000, value: 0.1 },
                { ts: 1300, value: 0.2 },
                { ts: 5000, value: 0.3 },
                { ts: 5300, value: 0.4 },
            ],
            [
                { ts: 1000, value: 0.5 },
                { ts: 1300, value: 0.6 },
                { ts: 5000, value: 0.7 },
                { ts: 5300, value: 0.8 },
            ],
        );

        expect(merged.timestamps).toEqual([1000, 1300, 3150, 5000, 5300]);
        expect(merged.leftValues).toEqual([0.1, 0.2, null, 0.3, 0.4]);
        expect(merged.rightValues).toEqual([0.5, 0.6, null, 0.7, 0.8]);
    });

    test("does not shatter continuous 15m series when left/right have 10s timestamp jitter", () => {
        // 900s cadence with 10s cross-series jitter: union diffs are [10, 890, 10, 890, 10, 890, 10].
        // Per-series cadence is 900s, so zero false gaps may be inserted.
        const merged = mergeDualMetricSeries(
            [
                { ts: 1000, value: 0.1 },
                { ts: 1900, value: 0.2 },
                { ts: 2800, value: 0.3 },
                { ts: 3700, value: 0.4 },
            ],
            [
                { ts: 1010, value: 0.5 },
                { ts: 1910, value: 0.6 },
                { ts: 2810, value: 0.7 },
                { ts: 3710, value: 0.8 },
            ],
        );

        expect(merged.timestamps).toEqual([1000, 1010, 1900, 1910, 2800, 2810, 3700, 3710]);
        // Leading right sample is null at ts=1000 (no backward smearing); afterwards carries smoothly.
        expect(merged.leftValues).toEqual([0.1, 0.1, 0.2, 0.2, 0.3, 0.3, 0.4, 0.4]);
        expect(merged.rightValues).toEqual([null, 0.5, 0.5, 0.6, 0.6, 0.7, 0.7, 0.8]);
    });

    test("projects deployment timestamps onto interpolated x positions and ignores out-of-range events", () => {
        const base = Date.parse("2026-12-23T00:00:00Z") / 1000;
        const timestamps = [base, base + 3600, base + 7200, base + 10800];

        const markers = projectEventsToChartMarkers(timestamps, [
            {
                id: "too-old",
                createdAt: "2026-12-22T23:00:00Z",
                label: "Deployed",
            },
            {
                id: "mid-first",
                createdAt: "2026-12-23T00:30:00Z",
                label: "Deployed",
            },
            {
                id: "quarter-third",
                createdAt: "2026-12-23T02:15:00Z",
                label: "Deployed",
            },
            {
                id: "future",
                createdAt: "2026-12-23T05:00:00Z",
                label: "Deployed",
            },
        ]);

        expect(markers.length).toBe(2);
        expect(markers[0]?.id).toBe("mid-first");
        expect(markers[0]?.x).toBe(0.5);
        expect(markers[1]?.id).toBe("quarter-third");
        expect(markers[1]?.x).toBe(2.25);
    });
});
