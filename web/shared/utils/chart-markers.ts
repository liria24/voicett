import type { CloudflareMetricPoint } from "../types/cloudflare";
import type { RailwayMetricPoint } from "../types/railway";

export interface MergedDualSeries {
    timestamps: number[];
    leftValues: Array<number | null>;
    rightValues: Array<number | null>;
}

export interface AlignedCloudflareSeries {
    timestamps: number[];
    requests: Array<number | null>;
    errors: Array<number | null>;
    cpuP50Ms: Array<number | null>;
    cpuP99Ms: Array<number | null>;
    hasP99: boolean;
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

function computeMedianPositiveStep(sortedTimestamps: readonly number[]): number | null {
    if (sortedTimestamps.length < 3) {
        return null;
    }
    const diffs: number[] = [];
    for (let i = 1; i < sortedTimestamps.length; i++) {
        const dt = sortedTimestamps[i]! - sortedTimestamps[i - 1]!;
        if (dt > 0) {
            diffs.push(dt);
        }
    }
    if (diffs.length < 2) {
        return null;
    }
    diffs.sort((a, b) => a - b);
    const mid = Math.floor(diffs.length / 2);
    return diffs.length % 2 === 1 ? diffs[mid]! : (diffs[mid - 1]! + diffs[mid]!) / 2;
}

/**
 * Aligns two unix-second metric series onto a single sorted timestamp axis.
 * Computes cadence per individual series so minor cross-series jitter never collapses
 * the gap threshold, carries forward only within a bounded jitter window (never backward
 * before a series starts or indefinitely after it ends), and inserts `null` gap sentinels
 * across genuine discontinuities (> 2.5x cadence).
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

    const leftSortedTs = Array.from(leftMap.keys()).sort((a, b) => a - b);
    const rightSortedTs = Array.from(rightMap.keys()).sort((a, b) => a - b);
    const rawTimestamps = Array.from(tsSet).sort((a, b) => a - b);

    const stepLeft = computeMedianPositiveStep(leftSortedTs);
    const stepRight = computeMedianPositiveStep(rightSortedTs);
    const perSeriesMax =
        stepLeft !== null && stepRight !== null
            ? Math.max(stepLeft, stepRight)
            : (stepLeft ?? stepRight);
    const medianStep = perSeriesMax ?? computeMedianPositiveStep(rawTimestamps);
    const gapThreshold = medianStep !== null ? Math.max(medianStep * 2.5, 180) : null;
    const carryForwardLimit =
        medianStep !== null ? Math.max(medianStep * 1.5, 180) : Number.POSITIVE_INFINITY;

    const timestamps: number[] = [];
    const leftValues: Array<number | null> = [];
    const rightValues: Array<number | null> = [];

    let lastLeft: number | null = null;
    let lastLeftTs = Number.NEGATIVE_INFINITY;
    let lastRight: number | null = null;
    let lastRightTs = Number.NEGATIVE_INFINITY;

    for (let i = 0; i < rawTimestamps.length; i++) {
        const ts = rawTimestamps[i]!;
        if (i > 0 && gapThreshold !== null) {
            const prevTs = rawTimestamps[i - 1]!;
            if (ts - prevTs > gapThreshold) {
                timestamps.push(Math.floor((prevTs + ts) / 2));
                leftValues.push(null);
                rightValues.push(null);
                lastLeft = null;
                lastLeftTs = Number.NEGATIVE_INFINITY;
                lastRight = null;
                lastRightTs = Number.NEGATIVE_INFINITY;
            }
        }
        const l = leftMap.get(ts);
        if (l !== undefined) {
            lastLeft = l;
            lastLeftTs = ts;
        } else if (ts - lastLeftTs > carryForwardLimit) {
            lastLeft = null;
        }
        const r = rightMap.get(ts);
        if (r !== undefined) {
            lastRight = r;
            lastRightTs = ts;
        } else if (ts - lastRightTs > carryForwardLimit) {
            lastRight = null;
        }
        timestamps.push(ts);
        leftValues.push(lastLeft);
        rightValues.push(lastRight);
    }

    return { timestamps, leftValues, rightValues };
}

/**
 * Aligns Cloudflare Workers metric points onto a sorted timestamp axis, inserting
 * `null` gap sentinels across discontinuities (> 2.5x median cadence) while keeping
 * requests, errors, CPU P50, and optional CPU P99 strictly index-aligned.
 */
export function alignCloudflareMetricSeries(
    points: readonly CloudflareMetricPoint[],
): AlignedCloudflareSeries {
    if (points.length === 0) {
        return {
            timestamps: [],
            requests: [],
            errors: [],
            cpuP50Ms: [],
            cpuP99Ms: [],
            hasP99: false,
        };
    }

    const byTs = new Map<number, CloudflareMetricPoint>();
    for (const p of points) {
        if (Number.isFinite(p.ts) && p.ts > 0) {
            byTs.set(p.ts, p);
        }
    }
    const rawTimestamps = Array.from(byTs.keys()).sort((a, b) => a - b);
    const medianStep = computeMedianPositiveStep(rawTimestamps);
    const gapThreshold = medianStep !== null ? Math.max(medianStep * 2.5, 180) : null;

    const timestamps: number[] = [];
    const requests: Array<number | null> = [];
    const errors: Array<number | null> = [];
    const cpuP50Ms: Array<number | null> = [];
    const cpuP99Ms: Array<number | null> = [];
    let hasP99 = false;

    for (let i = 0; i < rawTimestamps.length; i++) {
        const ts = rawTimestamps[i]!;
        if (i > 0 && gapThreshold !== null) {
            const prevTs = rawTimestamps[i - 1]!;
            if (ts - prevTs > gapThreshold) {
                timestamps.push(Math.floor((prevTs + ts) / 2));
                requests.push(null);
                errors.push(null);
                cpuP50Ms.push(null);
                cpuP99Ms.push(null);
            }
        }
        const pt = byTs.get(ts)!;
        timestamps.push(ts);
        requests.push(Number.isFinite(pt.requests) ? pt.requests : 0);
        errors.push(Number.isFinite(pt.errors) ? pt.errors : 0);
        cpuP50Ms.push(Number.isFinite(pt.cpu_p50_ms) ? pt.cpu_p50_ms : 0);
        if (typeof pt.cpu_p99_ms === "number" && Number.isFinite(pt.cpu_p99_ms)) {
            hasP99 = true;
            cpuP99Ms.push(pt.cpu_p99_ms);
        } else {
            cpuP99Ms.push(null);
        }
    }

    return { timestamps, requests, errors, cpuP50Ms, cpuP99Ms, hasP99 };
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
    const maxTs = timestamps.at(-1)!;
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
