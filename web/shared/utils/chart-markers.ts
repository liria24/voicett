import type { RailwayMetricPoint } from "../types/railway";

export interface MergedDualSeries {
    timestamps: number[];
    leftValues: number[];
    rightValues: number[];
}

export interface TimelineEventInput {
    id: string;
    createdAt: string;
    label: string;
    detail?: string;
}

export interface ComputedTimelineMarker {
    id: string;
    x: number;
    label: string;
    detail?: string;
}

/**
 * Aligns two unix-second metric series onto a single sorted timestamp axis.
 * When one series is missing an exact timestamp, carries forward the nearest prior value
 * (or first available value) so dual-axis lines never drop artificially to zero.
 */
export function mergeDualMetricSeries(
    left: readonly RailwayMetricPoint[],
    right: readonly RailwayMetricPoint[],
): MergedDualSeries {
    const tsSet = new Set<number>();
    const leftMap = new Map<number, number>();
    const rightMap = new Map<number, number>();

    for (const p of left) {
        tsSet.add(p.ts);
        leftMap.set(p.ts, p.value);
    }
    for (const p of right) {
        tsSet.add(p.ts);
        rightMap.set(p.ts, p.value);
    }

    const timestamps = Array.from(tsSet).sort((a, b) => a - b);
    const leftValues: number[] = [];
    const rightValues: number[] = [];

    let lastLeft = left[0]?.value ?? 0;
    let lastRight = right[0]?.value ?? 0;

    for (const ts of timestamps) {
        const l = leftMap.get(ts);
        if (l !== undefined) {
            lastLeft = l;
        }
        const r = rightMap.get(ts);
        if (r !== undefined) {
            lastRight = r;
        }
        leftValues.push(lastLeft);
        rightValues.push(lastRight);
    }

    return { timestamps, leftValues, rightValues };
}

/**
 * Projects ISO-8601 deployment timestamps onto continuous 0..(timestamps.length - 1) chart
 * coordinates via piecewise linear interpolation between adjacent sample timestamps.
 */
export function projectEventsToChartMarkers(
    timestamps: readonly number[],
    events: readonly TimelineEventInput[],
): ComputedTimelineMarker[] {
    if (timestamps.length < 2 || events.length === 0) {
        return [];
    }
    const minTs = timestamps[0]!;
    const maxTs = timestamps[timestamps.length - 1]!;
    if (maxTs <= minTs) {
        return [];
    }

    const out: ComputedTimelineMarker[] = [];
    for (const ev of events) {
        const ms = Date.parse(ev.createdAt);
        if (!Number.isFinite(ms)) {
            continue;
        }
        const sec = ms / 1000;
        if (sec < minTs || sec > maxTs) {
            continue;
        }

        // Binary search for the bracketing sample interval [lo, lo + 1].
        let lo = 0;
        let hi = timestamps.length - 1;
        while (lo + 1 < hi) {
            const mid = (lo + hi) >> 1;
            if (timestamps[mid]! <= sec) {
                lo = mid;
            } else {
                hi = mid;
            }
        }

        const t0 = timestamps[lo]!;
        const t1 = timestamps[hi]!;
        const frac = t1 > t0 ? (sec - t0) / (t1 - t0) : 0;
        const x = Math.round((lo + Math.max(0, Math.min(1, frac))) * 100) / 100;
        out.push({
            id: ev.id,
            x,
            label: ev.label,
            detail: ev.detail,
        });
    }

    return out.sort((a, b) => a.x - b.x);
}
