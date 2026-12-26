import type { AdminTimeSeriesResponse, TelemetryTimeBucket, TimeRange } from "../types/voicett";
import {
    formatCalendarDayUtc,
    formatShortTime,
    formatSlotRange,
    getTimeZoneShortLabel,
} from "./format";

export interface TelemetryGridSlot {
    startUnix: number;
    stepSeconds: number;
    hasActivity: boolean;
    requests: number;
    cacheHits: number;
    synthesizedRequests: number;
    errors: number;
    voicevoxRequests: number;
    chibiRequests: number;
    openjtalkRequests: number;
    p50Ms: number | null;
    p95Ms: number | null;
    rtf: number | null;
    peakActiveVcs: number;
    peakParentRssMb: number | null;
    peakVoicevoxRssMb: number | null;
    peakOjtRssMb: number | null;
}

export interface ContiguousTelemetryGrid {
    hasData: boolean;
    stepSeconds: number;
    labels: string[];
    tooltipLabels: string[];
    slots: TelemetryGridSlot[];
}

interface SlotAccum {
    hasActivity: boolean;
    requests: number;
    cacheHits: number;
    errors: number;
    voicevoxRequests: number;
    chibiRequests: number;
    openjtalkRequests: number;
    p50WeightedSum: number;
    p50Weight: number;
    p95Max: number;
    hasLatency: boolean;
    rtfWeightedSum: number;
    rtfWeight: number;
    peakActiveVcs: number;
    peakParentRssMb: number | null;
    peakVoicevoxRssMb: number | null;
    peakOjtRssMb: number | null;
}

const HOUR_SEC = 3600;
const THREE_HOURS_SEC = 3 * HOUR_SEC;
const DAY_SEC = 24 * HOUR_SEC;
const MAX_DAY_FORMATTER_CACHE = 32;
const localDayFormatterCache = new Map<string, Intl.DateTimeFormat>();
const shortUtcDateFormatter = new Intl.DateTimeFormat("en-US", {
    month: "short",
    day: "numeric",
    timeZone: "UTC",
});

function createAccum(): SlotAccum {
    return {
        hasActivity: false,
        requests: 0,
        cacheHits: 0,
        errors: 0,
        voicevoxRequests: 0,
        chibiRequests: 0,
        openjtalkRequests: 0,
        p50WeightedSum: 0,
        p50Weight: 0,
        p95Max: 0,
        hasLatency: false,
        rtfWeightedSum: 0,
        rtfWeight: 0,
        peakActiveVcs: 0,
        peakParentRssMb: null,
        peakVoicevoxRssMb: null,
        peakOjtRssMb: null,
    };
}

function latencyWeight(bucket: TelemetryTimeBucket): number {
    if (bucket.p50_ms <= 0) {
        return 0;
    }
    const synth = bucket.requests - bucket.cache_hits - bucket.errors;
    if (synth > 0) {
        return synth;
    }
    return bucket.requests > 0 ? bucket.requests : 1;
}

function maxNullable(cur: number | null, next: number): number {
    return cur === null ? next : Math.max(cur, next);
}

function accumulateBucket(acc: SlotAccum, b: TelemetryTimeBucket): void {
    acc.hasActivity = true;
    acc.requests += b.requests;
    acc.cacheHits += b.cache_hits;
    acc.errors += b.errors;
    acc.voicevoxRequests += b.voicevox_requests;
    acc.chibiRequests += b.chibi_requests;
    acc.openjtalkRequests += b.openjtalk_requests;

    const w = latencyWeight(b);
    if (w > 0) {
        acc.p50WeightedSum += b.p50_ms * w;
        acc.p50Weight += w;
        acc.hasLatency = true;
    }
    if (b.p95_ms > 0) {
        acc.p95Max = Math.max(acc.p95Max, b.p95_ms);
        acc.hasLatency = true;
    }
    if (Number.isFinite(b.rtf) && b.rtf > 0) {
        const synth = b.requests - b.cache_hits - b.errors;
        const rtfW = synth > 0 ? synth : b.requests > 0 ? b.requests : 1;
        acc.rtfWeightedSum += b.rtf * rtfW;
        acc.rtfWeight += rtfW;
    }
    if (b.peak_active_vcs > acc.peakActiveVcs) {
        acc.peakActiveVcs = b.peak_active_vcs;
    }
    acc.peakParentRssMb = maxNullable(acc.peakParentRssMb, b.peak_parent_rss_mb);
    acc.peakVoicevoxRssMb = maxNullable(acc.peakVoicevoxRssMb, b.peak_voicevox_rss_mb);
    acc.peakOjtRssMb = maxNullable(acc.peakOjtRssMb, b.peak_ojt_rss_mb);
}

function finalizeSlot(startUnix: number, stepSeconds: number, acc: SlotAccum): TelemetryGridSlot {
    const synthesized = Math.max(0, acc.requests - acc.cacheHits - acc.errors);
    return {
        startUnix,
        stepSeconds,
        hasActivity: acc.hasActivity,
        requests: acc.requests,
        cacheHits: acc.cacheHits,
        synthesizedRequests: synthesized,
        errors: acc.errors,
        voicevoxRequests: acc.voicevoxRequests,
        chibiRequests: acc.chibiRequests,
        openjtalkRequests: acc.openjtalkRequests,
        p50Ms:
            acc.hasLatency && acc.p50Weight > 0
                ? Math.round(acc.p50WeightedSum / acc.p50Weight)
                : null,
        p95Ms: acc.hasLatency && acc.p95Max > 0 ? acc.p95Max : null,
        rtf:
            acc.rtfWeight > 0
                ? Math.round((acc.rtfWeightedSum / acc.rtfWeight) * 1000) / 1000
                : null,
        peakActiveVcs: acc.peakActiveVcs,
        peakParentRssMb: acc.peakParentRssMb,
        peakVoicevoxRssMb: acc.peakVoicevoxRssMb,
        peakOjtRssMb: acc.peakOjtRssMb,
    };
}

function getLocalDayKeyFormatter(timeZone: string): Intl.DateTimeFormat {
    const hit = localDayFormatterCache.get(timeZone);
    if (hit) {
        return hit;
    }
    let fmt: Intl.DateTimeFormat;
    try {
        fmt = new Intl.DateTimeFormat("en-CA", {
            timeZone,
            year: "numeric",
            month: "2-digit",
            day: "2-digit",
        });
    } catch {
        fmt = new Intl.DateTimeFormat("en-CA", {
            timeZone: "UTC",
            year: "numeric",
            month: "2-digit",
            day: "2-digit",
        });
    }
    if (localDayFormatterCache.size >= MAX_DAY_FORMATTER_CACHE) {
        const first = localDayFormatterCache.keys().next().value;
        if (first !== undefined) {
            localDayFormatterCache.delete(first);
        }
    }
    localDayFormatterCache.set(timeZone, fmt);
    return fmt;
}

function formatIsoDayInZone(ms: number, timeZone: string): string {
    const parts = getLocalDayKeyFormatter(timeZone).formatToParts(new Date(ms));
    let year = "1970";
    let month = "01";
    let day = "01";
    for (const part of parts) {
        if (part.type === "year") {
            year = part.value;
        } else if (part.type === "month") {
            month = part.value;
        } else if (part.type === "day") {
            day = part.value;
        }
    }
    return `${year}-${month}-${day}`;
}

function resolveReferenceUnix(response: AdminTimeSeriesResponse): number {
    const parsedMs = Date.parse(response.timestamp);
    if (Number.isFinite(parsedMs)) {
        return Math.floor(parsedMs / 1000);
    }
    let maxTs = 0;
    for (const b of response.buckets) {
        if (b.window_start > maxTs) {
            maxTs = b.window_start;
        }
    }
    return maxTs;
}

/**
 * Projects sparse Sleep-Safe hourly telemetry buckets onto a contiguous, uniform time grid
 * for the requested range:
 * - `24h`: 1h slots (24 slots)
 * - `7d`: 3h slots (56 slots; aligns to 00/03/06/09/12/15/18/21 in both UTC and JST)
 * - `30d`: 1d calendar slots (30 slots aligned to `timeZone`)
 *
 * Request counts fill idle slots with `0`; latency and peak RSS emit `null` on idle slots
 * so line charts draw honest gaps rather than interpolating across empty days.
 */
export function buildContiguousTelemetryGrid(
    response: AdminTimeSeriesResponse | null,
    range: TimeRange,
    timeZone = "UTC",
): ContiguousTelemetryGrid {
    const buckets = response?.buckets ?? [];
    if (!response || buckets.length === 0) {
        return {
            hasData: false,
            stepSeconds: range === "30d" ? DAY_SEC : range === "7d" ? THREE_HOURS_SEC : HOUR_SEC,
            labels: [],
            tooltipLabels: [],
            slots: [],
        };
    }

    const refUnix = resolveReferenceUnix(response);
    const tz = timeZone.trim() || "UTC";

    if (range === "30d") {
        const endDayStr = formatIsoDayInZone(refUnix * 1000, tz);
        const [yStr, mStr, dStr] = endDayStr.split("-");
        const y = Number(yStr);
        const m = Number(mStr);
        const d = Number(dStr);

        // A rolling 30d (720h) window spans 31 local calendar days whenever `timestamp`
        // is not at exact local midnight; include the leading boundary day if any bucket falls on it
        // so chart totals stay consistent with range-wide summary cards.
        const leadingBoundaryKey = new Date(Date.UTC(y, m - 1, d - 30)).toISOString().slice(0, 10);
        const bucketDayKeys = buckets.map((b) => formatIsoDayInZone(b.window_start * 1000, tz));
        const hasLeadingBoundary = bucketDayKeys.includes(leadingBoundaryKey);
        const slotCount = hasLeadingBoundary ? 31 : 30;

        const dayKeys: string[] = [];
        const dayIndex = new Map<string, number>();
        const accums: SlotAccum[] = [];
        const startUnixList: number[] = [];

        for (let i = 0; i < slotCount; i++) {
            const utcMidnight = new Date(Date.UTC(y, m - 1, d - (slotCount - 1 - i)));
            const key = utcMidnight.toISOString().slice(0, 10);
            dayKeys.push(key);
            dayIndex.set(key, i);
            accums.push(createAccum());
            startUnixList.push(Math.floor(utcMidnight.getTime() / 1000));
        }

        for (let i = 0; i < buckets.length; i++) {
            const idx = dayIndex.get(bucketDayKeys[i]!);
            if (idx !== undefined) {
                accumulateBucket(accums[idx]!, buckets[i]!);
            }
        }

        const slots = accums.map((acc, i) => finalizeSlot(startUnixList[i]!, DAY_SEC, acc));
        const labels = dayKeys.map((key) =>
            shortUtcDateFormatter.format(new Date(`${key}T12:00:00Z`)),
        );
        const tooltipLabels = dayKeys.map((key) => {
            const dayTzLabel = getTimeZoneShortLabel(tz, new Date(`${key}T12:00:00Z`));
            return `${formatCalendarDayUtc(key)} (${dayTzLabel})`;
        });

        return {
            hasData: true,
            stepSeconds: DAY_SEC,
            labels,
            tooltipLabels,
            slots,
        };
    }

    const stepSeconds = range === "7d" ? THREE_HOURS_SEC : HOUR_SEC;
    const baseSlots = range === "7d" ? 56 : 24;
    const endSlotUnix = Math.floor(refUnix / stepSeconds) * stepSeconds;
    let firstSlotUnix = endSlotUnix - (baseSlots - 1) * stepSeconds;

    // Preserve an exact-boundary leading bucket (e.g., when timestamp is at exact :00:00).
    let earliestBucketSlot = endSlotUnix;
    for (const b of buckets) {
        const aligned = Math.floor(b.window_start / stepSeconds) * stepSeconds;
        if (aligned < earliestBucketSlot) {
            earliestBucketSlot = aligned;
        }
    }
    if (earliestBucketSlot === firstSlotUnix - stepSeconds) {
        firstSlotUnix = earliestBucketSlot;
    }

    const slotCount = Math.max(1, Math.floor((endSlotUnix - firstSlotUnix) / stepSeconds) + 1);
    const accums: SlotAccum[] = Array.from({ length: slotCount }, () => createAccum());

    for (const b of buckets) {
        const aligned = Math.floor(b.window_start / stepSeconds) * stepSeconds;
        const idx = Math.floor((aligned - firstSlotUnix) / stepSeconds);
        if (idx >= 0 && idx < slotCount) {
            accumulateBucket(accums[idx]!, b);
        }
    }

    const slots: TelemetryGridSlot[] = [];
    const labels: string[] = [];
    const tooltipLabels: string[] = [];

    for (let i = 0; i < slotCount; i++) {
        const startUnix = firstSlotUnix + i * stepSeconds;
        slots.push(finalizeSlot(startUnix, stepSeconds, accums[i]!));
        labels.push(formatShortTime(startUnix, range, tz));
        tooltipLabels.push(formatSlotRange(startUnix, stepSeconds, range, tz));
    }

    return {
        hasData: true,
        stepSeconds,
        labels,
        tooltipLabels,
        slots,
    };
}
