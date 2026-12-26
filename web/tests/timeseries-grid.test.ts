import { describe, expect, test } from "vitest";

import type { AdminTimeSeriesResponse, TelemetryTimeBucket } from "../shared/types/voicett";
import { buildContiguousTelemetryGrid } from "../shared/utils/timeseries-grid";

function makeBucket(overrides: Partial<TelemetryTimeBucket>): TelemetryTimeBucket {
    return {
        window_start: Math.floor(Date.parse("2026-12-24T10:00:00Z") / 1000),
        window_seconds: 3600,
        requests: 10,
        cache_hits: 4,
        cache_hit_rate: 0.4,
        errors: 0,
        rtf: 0.15,
        p50_ms: 120,
        p95_ms: 250,
        peak_active_vcs: 1,
        peak_parent_rss_mb: 32,
        peak_voicevox_rss_mb: 180,
        peak_ojt_rss_mb: 0,
        voicevox_requests: 8,
        chibi_requests: 2,
        openjtalk_requests: 0,
        ...overrides,
    };
}

describe("buildContiguousTelemetryGrid", () => {
    test("returns empty grid when response is null or has zero buckets", () => {
        const emptyNull = buildContiguousTelemetryGrid(null, "7d", "UTC");
        expect(emptyNull.hasData).toBe(false);
        expect(emptyNull.slots).toEqual([]);
        expect(emptyNull.labels).toEqual([]);

        const emptyBuckets = buildContiguousTelemetryGrid(
            { timestamp: "2026-12-24T12:00:00Z", range: "24h", buckets: [] },
            "24h",
            "Asia/Tokyo",
        );
        expect(emptyBuckets.hasData).toBe(false);
        expect(emptyBuckets.slots).toEqual([]);
    });

    test("builds 24 contiguous 1h slots for 24h range with zero requests and null latency/RSS on idle hours", () => {
        const refIso = "2026-12-24T12:30:00Z";
        const b1 = makeBucket({
            window_start: Math.floor(Date.parse("2026-12-23T15:00:00Z") / 1000),
            requests: 20,
            cache_hits: 12,
            errors: 1,
            p50_ms: 100,
            p95_ms: 240,
            peak_parent_rss_mb: 38,
            peak_voicevox_rss_mb: 210,
        });
        const b2 = makeBucket({
            window_start: Math.floor(Date.parse("2026-12-24T12:00:00Z") / 1000),
            requests: 5,
            cache_hits: 5,
            errors: 0,
            p50_ms: 0,
            p95_ms: 0,
            peak_parent_rss_mb: 34,
            peak_voicevox_rss_mb: 0,
        });
        const resp: AdminTimeSeriesResponse = {
            timestamp: refIso,
            range: "24h",
            buckets: [b1, b2],
        };

        const grid = buildContiguousTelemetryGrid(resp, "24h", "Asia/Tokyo");
        expect(grid.hasData).toBe(true);
        expect(grid.slots.length).toBe(24);
        expect(grid.labels.length).toBe(24);
        expect(grid.tooltipLabels.length).toBe(24);

        // First slot is 2026-12-23T13:00Z (= 22:00 JST)
        expect(grid.labels[0]).toBe("22:00");
        expect(grid.slots[0]?.requests).toBe(0);
        expect(grid.slots[0]?.p50Ms).toBeNull();
        expect(grid.slots[0]?.p95Ms).toBeNull();
        expect(grid.slots[0]?.peakParentRssMb).toBeNull();

        // b1 at 15:00Z (= 00:00 JST, index 2)
        expect(grid.slots[2]?.requests).toBe(20);
        expect(grid.slots[2]?.cacheHits).toBe(12);
        expect(grid.slots[2]?.synthesizedRequests).toBe(7);
        expect(grid.slots[2]?.errors).toBe(1);
        expect(grid.slots[2]?.p50Ms).toBe(100);
        expect(grid.slots[2]?.p95Ms).toBe(240);
        expect(grid.slots[2]?.peakVoicevoxRssMb).toBe(210);

        // b2 at 12:00Z (= 21:00 JST, last index 23): all cache hits -> no latency samples
        expect(grid.labels[23]).toBe("21:00");
        expect(grid.slots[23]?.requests).toBe(5);
        expect(grid.slots[23]?.p50Ms).toBeNull();
        expect(grid.slots[23]?.p95Ms).toBeNull();
        expect(grid.slots[23]?.peakParentRssMb).toBe(34);
    });

    test("aggregates sparse hourly buckets into 56 contiguous 3h slots for 7d range", () => {
        const refIso = "2026-12-24T14:20:00Z"; // aligns to 12:00Z 3h slot
        // Two hours inside the same 12:00–15:00Z 3h slot
        const h12 = makeBucket({
            window_start: Math.floor(Date.parse("2026-12-24T12:00:00Z") / 1000),
            requests: 12,
            cache_hits: 2,
            errors: 0, // weight = 10
            voicevox_requests: 10,
            chibi_requests: 2,
            rtf: 0.1,
            p50_ms: 100,
            p95_ms: 200,
            peak_active_vcs: 1,
            peak_parent_rss_mb: 30,
        });
        const h13 = makeBucket({
            window_start: Math.floor(Date.parse("2026-12-24T13:00:00Z") / 1000),
            requests: 32,
            cache_hits: 2,
            errors: 0, // weight = 30
            voicevox_requests: 20,
            chibi_requests: 12,
            rtf: 0.3,
            p50_ms: 200,
            p95_ms: 420,
            peak_active_vcs: 3,
            peak_parent_rss_mb: 44,
        });
        const resp: AdminTimeSeriesResponse = {
            timestamp: refIso,
            range: "7d",
            buckets: [h12, h13],
        };

        const grid = buildContiguousTelemetryGrid(resp, "7d", "UTC");
        expect(grid.hasData).toBe(true);
        expect(grid.slots.length).toBe(56);
        const last = grid.slots.at(-1)!;
        expect(last.voicevoxRequests).toBe(30);
        expect(last.chibiRequests).toBe(14);
        // Weighted average P50 = (100*10 + 200*30) / 40 = 175
        expect(last.p50Ms).toBe(175);
        expect(last.p95Ms).toBe(420);
        // Weighted average RTF = (0.1*10 + 0.3*30) / 40 = 0.25
        expect(last.rtf).toBe(0.25);
        expect(last.peakActiveVcs).toBe(3);
        expect(last.peakParentRssMb).toBe(44);

        // Prior idle slot has 0 requests and null latency
        expect(grid.slots[54]?.requests).toBe(0);
        expect(grid.slots[54]?.p50Ms).toBeNull();
        expect(grid.slots[54]?.p95Ms).toBeNull();
    });

    test("rolls up 30d range into 30 unique local calendar days respecting timezone boundaries", () => {
        // 2026-12-23T16:00:00Z is Dec 23 in UTC, but Dec 24 01:00 in Asia/Tokyo (JST)
        const crossBucket = makeBucket({
            window_start: Math.floor(Date.parse("2026-12-23T16:00:00Z") / 1000),
            requests: 15,
            voicevox_requests: 15,
            chibi_requests: 0,
            p50_ms: 140,
            p95_ms: 310,
        });
        const resp: AdminTimeSeriesResponse = {
            timestamp: "2026-12-24T10:00:00Z", // Dec 24 in both UTC and JST
            range: "30d",
            buckets: [crossBucket],
        };

        const utcGrid = buildContiguousTelemetryGrid(resp, "30d", "UTC");
        expect(utcGrid.slots.length).toBe(30);
        expect(new Set(utcGrid.labels).size).toBe(30);
        expect(utcGrid.labels.at(-2)).toBe("Dec 23");
        expect(utcGrid.labels.at(-1)).toBe("Dec 24");
        expect(utcGrid.slots.at(-2)?.requests).toBe(15);
        expect(utcGrid.slots.at(-1)?.requests).toBe(0);

        const jstGrid = buildContiguousTelemetryGrid(resp, "30d", "Asia/Tokyo");
        expect(jstGrid.slots.length).toBe(30);
        expect(jstGrid.labels.at(-1)).toBe("Dec 24");
        expect(jstGrid.slots.at(-2)?.requests).toBe(0);
        expect(jstGrid.slots.at(-1)?.requests).toBe(15);
        expect(jstGrid.tooltipLabels.at(-1)).toContain("JST");
    });

    test("preserves 31st leading boundary day in 30d rolling windows and computes per-day DST timezone labels", () => {
        // 30 days (720h) before Nov 15 12:00Z is Oct 16 12:00Z (30 calendar days earlier -> 31-day span)
        const boundaryBucket = makeBucket({
            window_start: Math.floor(Date.parse("2026-10-16T18:00:00Z") / 1000),
            requests: 9,
            voicevox_requests: 9,
            chibi_requests: 0,
        });
        const resp: AdminTimeSeriesResponse = {
            timestamp: "2026-11-15T12:00:00Z",
            range: "30d",
            buckets: [boundaryBucket],
        };

        const nyGrid = buildContiguousTelemetryGrid(resp, "30d", "America/New_York");
        expect(nyGrid.slots.length).toBe(31);
        expect(nyGrid.slots[0]?.requests).toBe(9);
        // Oct 16 is EDT, Nov 15 is EST in America/New_York
        expect(nyGrid.tooltipLabels[0]).toContain("EDT");
        expect(nyGrid.tooltipLabels.at(-1)).toContain("EST");
    });
});
