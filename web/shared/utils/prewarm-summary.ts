import type {
    TelemetryPrewarmSourceSummary,
    TelemetryPrewarmSummary,
    TelemetryResponse,
    TimeRange,
} from "../types/voicett";

export type PrewarmSourceKey =
    | "join_predict"
    | "vc_join"
    | "typing"
    | "voice_change"
    | "queue_next";

export interface PrewarmSourceRow {
    source: string;
    label: string;
    description: string;
    attempts: number;
    hits: number;
    hitRate: number;
    skippedGuard: number;
    skippedCooldown: number;
    errors: number;
}

export interface MergedPrewarmSummary {
    attempts: number;
    hits: number;
    hitRate: number;
    skippedGuard: number;
    skippedCooldown: number;
    errors: number;
    totalEvents: number;
    windowLabel: string;
    rows: PrewarmSourceRow[];
}

const KNOWN_SOURCE_META: ReadonlyArray<{
    source: PrewarmSourceKey;
    label: string;
    description: string;
}> = [
    {
        source: "join_predict",
        label: "Join predict",
        description: "Top historical VC speaker warmed on /join",
    },
    {
        source: "vc_join",
        label: "VC join",
        description: "Muted member joining or muting in active VC",
    },
    {
        source: "typing",
        label: "Typing",
        description: "Speculative prewarm on Discord typing indicator",
    },
    {
        source: "voice_change",
        label: "Voice change",
        description: "Immediate warm after /voice speaker change",
    },
    {
        source: "queue_next",
        label: "Queue next",
        description: "Lookahead for next queued utterance in VC",
    },
];

function computeHitRate(hits: number, attempts: number): number {
    if (attempts <= 0 || hits <= 0) {
        return 0;
    }
    return Math.min(1, hits / attempts);
}

function addSourceSummary(
    target: Map<string, TelemetryPrewarmSourceSummary>,
    summary: TelemetryPrewarmSummary | undefined,
): void {
    if (!summary?.by_source) {
        return;
    }
    for (const [source, stats] of Object.entries(summary.by_source)) {
        const cur = target.get(source) ?? {
            attempts: 0,
            hits: 0,
            hit_rate: 0,
            skipped_guard: 0,
            skipped_cooldown: 0,
            errors: 0,
        };
        cur.attempts += Math.max(0, stats.attempts || 0);
        cur.hits += Math.max(0, stats.hits || 0);
        cur.skipped_guard += Math.max(0, stats.skipped_guard || 0);
        cur.skipped_cooldown += Math.max(0, stats.skipped_cooldown || 0);
        cur.errors += Math.max(0, stats.errors || 0);
        target.set(source, cur);
    }
}

/**
 * Merges flushed rollup prewarm telemetry (24h or 7d) with the live unflushed current window
 * so dashboards reflect recent prewarm outcomes without waiting for the next hourly rollup.
 */
export function buildPrewarmSummary(
    telemetry: TelemetryResponse | null | undefined,
    range: TimeRange,
): MergedPrewarmSummary | null {
    if (!telemetry) {
        return null;
    }
    const rollup = range === "24h" ? telemetry.last_24h.prewarm : telemetry.last_7d.prewarm;
    const current = telemetry.current_window.prewarm;
    const windowLabel = range === "24h" ? "24h + live" : range === "7d" ? "7d + live" : "7d + live";

    const mergedBySource = new Map<string, TelemetryPrewarmSourceSummary>();
    addSourceSummary(mergedBySource, rollup);
    addSourceSummary(mergedBySource, current);

    let attempts = Math.max(0, rollup?.attempts ?? 0) + Math.max(0, current?.attempts ?? 0);
    let hits = Math.max(0, rollup?.hits ?? 0) + Math.max(0, current?.hits ?? 0);
    let skippedGuard =
        Math.max(0, rollup?.skipped_guard ?? 0) + Math.max(0, current?.skipped_guard ?? 0);
    let skippedCooldown =
        Math.max(0, rollup?.skipped_cooldown ?? 0) + Math.max(0, current?.skipped_cooldown ?? 0);
    let errors = Math.max(0, rollup?.errors ?? 0) + Math.max(0, current?.errors ?? 0);

    // Fall back to summing source rows if top-level totals were omitted.
    if (
        attempts === 0 &&
        hits === 0 &&
        skippedGuard === 0 &&
        skippedCooldown === 0 &&
        errors === 0
    ) {
        for (const s of mergedBySource.values()) {
            attempts += s.attempts;
            hits += s.hits;
            skippedGuard += s.skipped_guard;
            skippedCooldown += s.skipped_cooldown;
            errors += s.errors;
        }
    }

    const rows: PrewarmSourceRow[] = [];
    const seen = new Set<string>();
    for (const meta of KNOWN_SOURCE_META) {
        seen.add(meta.source);
        const s = mergedBySource.get(meta.source);
        const srcAttempts = s?.attempts ?? 0;
        const srcHits = s?.hits ?? 0;
        const srcGuard = s?.skipped_guard ?? 0;
        const srcCooldown = s?.skipped_cooldown ?? 0;
        const srcErrors = s?.errors ?? 0;
        if (srcAttempts + srcHits + srcGuard + srcCooldown + srcErrors === 0) {
            continue;
        }
        rows.push({
            source: meta.source,
            label: meta.label,
            description: meta.description,
            attempts: srcAttempts,
            hits: srcHits,
            hitRate: computeHitRate(srcHits, srcAttempts),
            skippedGuard: srcGuard,
            skippedCooldown: srcCooldown,
            errors: srcErrors,
        });
    }
    for (const [source, s] of mergedBySource.entries()) {
        if (seen.has(source)) {
            continue;
        }
        if (s.attempts + s.hits + s.skipped_guard + s.skipped_cooldown + s.errors === 0) {
            continue;
        }
        rows.push({
            source,
            label: source,
            description: "Custom prewarm source",
            attempts: s.attempts,
            hits: s.hits,
            hitRate: computeHitRate(s.hits, s.attempts),
            skippedGuard: s.skipped_guard,
            skippedCooldown: s.skipped_cooldown,
            errors: s.errors,
        });
    }

    const totalEvents = attempts + hits + skippedGuard + skippedCooldown + errors;
    return {
        attempts,
        hits,
        hitRate: computeHitRate(hits, attempts),
        skippedGuard,
        skippedCooldown,
        errors,
        totalEvents,
        windowLabel,
        rows,
    };
}
