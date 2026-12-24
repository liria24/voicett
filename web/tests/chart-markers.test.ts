import { describe, expect, test } from "bun:test";
import {
    mergeDualMetricSeries,
    projectEventsToChartMarkers,
} from "../shared/utils/chart-markers";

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
