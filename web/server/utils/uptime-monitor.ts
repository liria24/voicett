import type {
    AdminUptimeBucket,
    AdminUptimeResponse,
    PublicServiceStatus,
    UptimeStatus,
    UptimeWindow,
} from "../../shared/types/voicett";
import { type EnvRecord, isRecord, readEnvString } from "./env";
import type { FetchLike } from "./voicett-client";

export const UPTIME_PROBE_TIMEOUT_MS = 5_000;
export const UPTIME_RETRY_DELAY_MS = 5_000;
const MINUTE_RETENTION_SECONDS = 96 * 3600; // 4 days (covers 72h + safe buffer)
const HOURLY_RETENTION_SECONDS = 95 * 86400; // 95 days (covers 90d + safe buffer)

export type MinuteCheckStatus = "operational" | "degraded" | "down";
export type MinuteCheckReason =
    | "restart"
    | "discord_disconnected"
    | "http_error"
    | "unreachable"
    | null;

export interface D1RunMeta {
    changes?: number;
}

export interface D1RunResult {
    success?: boolean;
    meta?: D1RunMeta;
}

export interface D1AllResult<T> {
    results?: T[];
}

export interface D1PreparedStatementLike {
    bind(...values: unknown[]): D1PreparedStatementLike;
    first<T = Record<string, unknown>>(): Promise<T | null>;
    all<T = Record<string, unknown>>(): Promise<D1AllResult<T>>;
    run(): Promise<D1RunResult>;
}

export interface D1DatabaseLike {
    prepare(query: string): D1PreparedStatementLike;
}

export interface UptimeMonitorStateRow {
    last_minute_unix: number;
    last_status: MinuteCheckStatus;
    last_reason: MinuteCheckReason;
    last_boot_id: string | null;
    last_checked_at: number;
    last_latency_ms: number | null;
}

interface UptimeHourlyDbRow {
    hour_unix: number;
    total_minutes: number;
    operational_minutes: number;
    degraded_minutes: number;
    down_minutes: number;
    restart_count: number;
    first_minute_unix: number;
}

interface EarliestDbRow {
    earliest: number | null;
}

export interface HealthProbeOutcome {
    kind: MinuteCheckStatus;
    reason: MinuteCheckReason;
    bootId: string | null;
    latencyMs: number | null;
    retried: boolean;
}

export interface RunUptimeCronOptions {
    scheduledTimeMs?: number;
    nowFn?: () => number;
    fetchImpl?: FetchLike;
    sleepImpl?: (ms: number) => Promise<void>;
    probeTimeoutMs?: number;
    retryDelayMs?: number;
}

export interface RunUptimeCronResult {
    recorded: boolean;
    skipped?: "unconfigured" | "no_db" | "duplicate_minute";
    minuteUnix?: number;
    status?: MinuteCheckStatus;
    reason?: MinuteCheckReason;
    bootId?: string | null;
    latencyMs?: number | null;
    retried?: boolean;
}

function defaultSleep(ms: number): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, ms));
}

export function readD1Database(env: EnvRecord): D1DatabaseLike | null {
    const candidate = env.DB;
    if (!isRecord(candidate)) {
        return null;
    }
    if (typeof candidate.prepare !== "function") {
        return null;
    }
    return candidate as unknown as D1DatabaseLike;
}

interface SingleProbeAttempt {
    ok: boolean;
    httpStatus: number | null;
    discordConnected: boolean;
    bootId: string | null;
    latencyMs: number | null;
}

async function attemptHealthProbe(
    baseUrl: string,
    fetchImpl: FetchLike,
    timeoutMs: number,
    nowFn: () => number,
): Promise<SingleProbeAttempt> {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    const started = nowFn();

    try {
        const res = await fetchImpl(`${baseUrl}/health`, {
            method: "GET",
            headers: { Accept: "application/json" },
            signal: controller.signal,
        });
        const latencyMs = Math.max(0, Math.round(nowFn() - started));
        if (!res.ok) {
            return {
                ok: false,
                httpStatus: res.status,
                discordConnected: false,
                bootId: null,
                latencyMs: null,
            };
        }

        let raw: unknown;
        try {
            raw = await res.json();
        } catch {
            return {
                ok: false,
                httpStatus: res.status,
                discordConnected: false,
                bootId: null,
                latencyMs: null,
            };
        }

        if (!isRecord(raw)) {
            return {
                ok: false,
                httpStatus: res.status,
                discordConnected: false,
                bootId: null,
                latencyMs: null,
            };
        }

        const status = typeof raw.status === "string" ? raw.status.trim().toLowerCase() : "";
        if (status !== "ok") {
            return {
                ok: false,
                httpStatus: res.status,
                discordConnected: false,
                bootId: null,
                latencyMs: null,
            };
        }

        const modules = isRecord(raw.modules) ? raw.modules : null;
        const discordConnected = modules ? modules.voicett !== false : true;
        const bootId =
            typeof raw.boot_id === "string" && raw.boot_id.trim() !== ""
                ? raw.boot_id.trim()
                : null;

        return {
            ok: true,
            httpStatus: res.status,
            discordConnected,
            bootId,
            latencyMs,
        };
    } catch {
        return {
            ok: false,
            httpStatus: null,
            discordConnected: false,
            bootId: null,
            latencyMs: null,
        };
    } finally {
        clearTimeout(timer);
    }
}

/**
 * Probes the voicett bot `/health` endpoint. On initial failure (timeout, network error,
 * non-2xx, or malformed payload), waits 5 seconds and retries once before confirming `down`.
 */
export async function probeBotHealth(
    baseUrl: string,
    options?: {
        fetchImpl?: FetchLike;
        sleepImpl?: (ms: number) => Promise<void>;
        nowFn?: () => number;
        timeoutMs?: number;
        retryDelayMs?: number;
    },
): Promise<HealthProbeOutcome> {
    const fetchImpl = options?.fetchImpl ?? fetch;
    const sleepImpl = options?.sleepImpl ?? defaultSleep;
    const nowFn = options?.nowFn ?? Date.now;
    const timeoutMs = options?.timeoutMs ?? UPTIME_PROBE_TIMEOUT_MS;
    const retryDelayMs = options?.retryDelayMs ?? UPTIME_RETRY_DELAY_MS;
    const normalizedBase = baseUrl.replace(/\/+$/, "");

    let attempt = await attemptHealthProbe(normalizedBase, fetchImpl, timeoutMs, nowFn);
    let retried = false;

    if (!attempt.ok) {
        retried = true;
        if (retryDelayMs > 0) {
            await sleepImpl(retryDelayMs);
        }
        attempt = await attemptHealthProbe(normalizedBase, fetchImpl, timeoutMs, nowFn);
    }

    if (!attempt.ok) {
        return {
            kind: "down",
            reason: attempt.httpStatus !== null ? "http_error" : "unreachable",
            bootId: null,
            latencyMs: null,
            retried,
        };
    }

    if (!attempt.discordConnected) {
        return {
            kind: "degraded",
            reason: "discord_disconnected",
            bootId: attempt.bootId,
            latencyMs: attempt.latencyMs,
            retried,
        };
    }

    return {
        kind: "operational",
        reason: null,
        bootId: attempt.bootId,
        latencyMs: attempt.latencyMs,
        retried,
    };
}

function normalizeMinuteStatus(raw: unknown): MinuteCheckStatus {
    if (raw === "operational" || raw === "degraded" || raw === "down") {
        return raw;
    }
    return "down";
}

function normalizeMinuteReason(raw: unknown): MinuteCheckReason {
    if (
        raw === "restart" ||
        raw === "discord_disconnected" ||
        raw === "http_error" ||
        raw === "unreachable"
    ) {
        return raw;
    }
    return null;
}

export async function queryD1MonitorState(
    db: D1DatabaseLike,
): Promise<UptimeMonitorStateRow | null> {
    const row = await db
        .prepare(
            `SELECT last_minute_unix, last_status, last_reason, last_boot_id, last_checked_at, last_latency_ms
             FROM uptime_monitor_state
             WHERE id = 1`,
        )
        .first<Record<string, unknown>>();

    if (!row) {
        return null;
    }

    const lastMinuteUnix = Number(row.last_minute_unix ?? 0);
    const lastCheckedAt = Number(row.last_checked_at ?? 0);
    if (!Number.isFinite(lastMinuteUnix) || lastMinuteUnix <= 0) {
        return null;
    }

    return {
        last_minute_unix: lastMinuteUnix,
        last_status: normalizeMinuteStatus(row.last_status),
        last_reason: normalizeMinuteReason(row.last_reason),
        last_boot_id:
            typeof row.last_boot_id === "string" && row.last_boot_id.trim() !== ""
                ? row.last_boot_id
                : null,
        last_checked_at: Number.isFinite(lastCheckedAt) ? lastCheckedAt : lastMinuteUnix,
        last_latency_ms:
            typeof row.last_latency_ms === "number" && Number.isFinite(row.last_latency_ms)
                ? row.last_latency_ms
                : null,
    };
}

/**
 * Executes one scheduled 1-minute hybrid uptime check and records an immutable minute entry in D1.
 *
 * Hybrid guarantee:
 * - External HTTP probe catches full outages even while the bot process is completely stopped.
 * - Comparing opaque `boot_id` against the previous healthy check catches mid-minute restarts
 *   (deploy swaps / crash restarts that recover between Cron ticks) and marks that minute as
 *   `degraded` (`reason = "restart"`).
 * - Duplicate triggers for the same UTC minute are ignored (`INSERT OR IGNORE`) and hourly rollups
 *   are recomputed directly from `uptime_minutes`, preventing double-counting or retroactive drift.
 */
export async function runUptimeCronCheck(
    env: EnvRecord,
    options?: RunUptimeCronOptions,
): Promise<RunUptimeCronResult> {
    const db = readD1Database(env);
    if (!db) {
        return { recorded: false, skipped: "no_db" };
    }

    const baseUrl = (readEnvString(env, "VOICETT_API_BASE_URL") ?? "").replace(/\/+$/, "");
    if (!baseUrl) {
        return { recorded: false, skipped: "unconfigured" };
    }

    const nowFn = options?.nowFn ?? Date.now;
    const scheduledMs = options?.scheduledTimeMs ?? nowFn();
    const minuteUnix = Math.floor(scheduledMs / 60_000) * 60;
    const hourUnix = Math.floor(minuteUnix / 3600) * 3600;

    const prevState = await queryD1MonitorState(db);
    const probe = await probeBotHealth(baseUrl, {
        fetchImpl: options?.fetchImpl,
        sleepImpl: options?.sleepImpl,
        nowFn,
        timeoutMs: options?.probeTimeoutMs,
        retryDelayMs: options?.retryDelayMs,
    });

    const checkedAt = Math.floor(nowFn() / 1000);

    let finalStatus: MinuteCheckStatus = probe.kind;
    let finalReason: MinuteCheckReason = probe.reason;

    const restartedMidMinute =
        probe.kind === "operational" &&
        prevState !== null &&
        prevState.last_status !== "down" &&
        prevState.last_boot_id !== null &&
        probe.bootId !== null &&
        prevState.last_boot_id !== probe.bootId;

    if (restartedMidMinute) {
        finalStatus = "degraded";
        finalReason = "restart";
    }

    const insertRes = await db
        .prepare(
            `INSERT OR IGNORE INTO uptime_minutes (
                minute_unix, status, reason, boot_id, latency_ms, checked_at
            ) VALUES (?, ?, ?, ?, ?, ?)`,
        )
        .bind(minuteUnix, finalStatus, finalReason, probe.bootId, probe.latencyMs, checkedAt)
        .run();

    const inserted = (insertRes.meta?.changes ?? 0) > 0;
    if (!inserted) {
        return {
            recorded: false,
            skipped: "duplicate_minute",
            minuteUnix,
            status: finalStatus,
            reason: finalReason,
            bootId: probe.bootId,
            latencyMs: probe.latencyMs,
            retried: probe.retried,
        };
    }

    // Recompute the single UTC hour directly from immutable minute rows (<= 60 PK-indexed rows).
    await db
        .prepare(
            `INSERT INTO uptime_hourly (
                hour_unix,
                total_minutes,
                operational_minutes,
                degraded_minutes,
                down_minutes,
                restart_count,
                first_minute_unix
            )
            SELECT
                ?,
                COUNT(*),
                COALESCE(SUM(CASE WHEN status = 'operational' THEN 1 ELSE 0 END), 0),
                COALESCE(SUM(CASE WHEN status = 'degraded' THEN 1 ELSE 0 END), 0),
                COALESCE(SUM(CASE WHEN status = 'down' THEN 1 ELSE 0 END), 0),
                COALESCE(SUM(CASE WHEN reason = 'restart' THEN 1 ELSE 0 END), 0),
                MIN(minute_unix)
            FROM uptime_minutes
            WHERE minute_unix >= ? AND minute_unix < ?
            ON CONFLICT(hour_unix) DO UPDATE SET
                total_minutes = excluded.total_minutes,
                operational_minutes = excluded.operational_minutes,
                degraded_minutes = excluded.degraded_minutes,
                down_minutes = excluded.down_minutes,
                restart_count = excluded.restart_count,
                first_minute_unix = excluded.first_minute_unix`,
        )
        .bind(hourUnix, hourUnix, hourUnix + 3600)
        .run();

    // Advance monitor state while preserving last known boot_id across outages.
    await db
        .prepare(
            `INSERT INTO uptime_monitor_state (
                id,
                last_minute_unix,
                last_status,
                last_reason,
                last_boot_id,
                last_checked_at,
                last_latency_ms
            ) VALUES (1, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(id) DO UPDATE SET
                last_minute_unix = CASE
                    WHEN excluded.last_minute_unix >= uptime_monitor_state.last_minute_unix THEN excluded.last_minute_unix
                    ELSE uptime_monitor_state.last_minute_unix
                END,
                last_status = CASE
                    WHEN excluded.last_minute_unix >= uptime_monitor_state.last_minute_unix THEN excluded.last_status
                    ELSE uptime_monitor_state.last_status
                END,
                last_reason = CASE
                    WHEN excluded.last_minute_unix >= uptime_monitor_state.last_minute_unix THEN excluded.last_reason
                    ELSE uptime_monitor_state.last_reason
                END,
                last_boot_id = CASE
                    WHEN excluded.last_minute_unix >= uptime_monitor_state.last_minute_unix AND excluded.last_boot_id IS NOT NULL THEN excluded.last_boot_id
                    ELSE uptime_monitor_state.last_boot_id
                END,
                last_checked_at = CASE
                    WHEN excluded.last_minute_unix >= uptime_monitor_state.last_minute_unix THEN excluded.last_checked_at
                    ELSE uptime_monitor_state.last_checked_at
                END,
                last_latency_ms = CASE
                    WHEN excluded.last_minute_unix >= uptime_monitor_state.last_minute_unix THEN excluded.last_latency_ms
                    ELSE uptime_monitor_state.last_latency_ms
                END`,
        )
        .bind(minuteUnix, finalStatus, finalReason, probe.bootId, checkedAt, probe.latencyMs)
        .run();

    // Periodic lightweight pruning keeps D1 compact without running DELETE on every single tick.
    if (minuteUnix % 3600 === 0) {
        await db
            .prepare(`DELETE FROM uptime_minutes WHERE minute_unix < ?`)
            .bind(minuteUnix - MINUTE_RETENTION_SECONDS)
            .run();
    }
    if (minuteUnix % 86400 === 0) {
        await db
            .prepare(`DELETE FROM uptime_hourly WHERE hour_unix < ?`)
            .bind(hourUnix - HOURLY_RETENTION_SECONDS)
            .run();
    }

    return {
        recorded: true,
        minuteUnix,
        status: finalStatus,
        reason: finalReason,
        bootId: probe.bootId,
        latencyMs: probe.latencyMs,
        retried: probe.retried,
    };
}

export function classifyD1Bucket(
    totalMinutes: number,
    operationalMinutes: number,
    degradedMinutes: number,
    downMinutes: number,
    isDaily: boolean,
): { status: UptimeStatus; uptimePct: number; downtimeMinutes: number } {
    if (totalMinutes <= 0) {
        return { status: "no_data", uptimePct: 0, downtimeMinutes: 0 };
    }

    const clampedOnline = Math.min(totalMinutes, Math.max(0, operationalMinutes));
    const clampedDegraded = Math.max(0, degradedMinutes);
    const clampedDown = Math.max(0, downMinutes);
    const interrupted = Math.min(totalMinutes, clampedDegraded + clampedDown);

    if (interrupted === 0) {
        return { status: "operational", uptimePct: 100, downtimeMinutes: 0 };
    }

    const rawPct = Math.round((clampedOnline / totalMinutes) * 10000) / 100;
    const uptimePct = Math.min(99.99, Math.max(0, rawPct));

    if (!isDaily) {
        // Hourly bar (72h): strictly green only at 100%, red on any confirmed outage, amber on restart/degraded.
        const status: UptimeStatus = clampedDown > 0 ? "down" : "degraded";
        return { status, uptimePct, downtimeMinutes: interrupted };
    }

    // Daily bar (30d / 90d): strictly green only at 100%, red on confirmed outage dropping below 99.0%, else amber.
    const status: UptimeStatus = clampedDown > 0 && uptimePct < 99.0 ? "down" : "degraded";
    return { status, uptimePct, downtimeMinutes: interrupted };
}

function formatUtcDay(unixSeconds: number): string {
    return new Date(unixSeconds * 1000).toISOString().slice(0, 10);
}

function formatUtcIso(unixSeconds: number): string {
    return new Date(unixSeconds * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
}

/**
 * Builds an immutable uptime history snapshot strictly from finalized D1 rows.
 * Because expected minutes equal finalized probe counts rather than elapsed seconds,
 * values never flicker depending on which second of the minute a user refreshes.
 */
export async function queryD1UptimeSnapshot(
    db: D1DatabaseLike,
    window: UptimeWindow,
    nowMs = Date.now(),
): Promise<AdminUptimeResponse> {
    const nowSec = Math.floor(nowMs / 1000);
    const nowDate = new Date(nowSec * 1000);

    let sinceUnix: number;
    let bucketSecs: number;
    let numBuckets: number;
    let isDaily: boolean;

    if (window === "30d" || window === "90d") {
        isDaily = true;
        numBuckets = window === "30d" ? 30 : 90;
        bucketSecs = 86400;
        const todayStartSec = Math.floor(
            Date.UTC(nowDate.getUTCFullYear(), nowDate.getUTCMonth(), nowDate.getUTCDate()) / 1000,
        );
        sinceUnix = todayStartSec - (numBuckets - 1) * 86400;
    } else {
        isDaily = false;
        numBuckets = 72;
        bucketSecs = 3600;
        const curHourStart = Math.floor(nowSec / 3600) * 3600;
        sinceUnix = curHourStart - (numBuckets - 1) * 3600;
    }

    const [earliestRow, hourlyResult] = await Promise.all([
        db
            .prepare(`SELECT MIN(first_minute_unix) AS earliest FROM uptime_hourly`)
            .first<EarliestDbRow>(),
        db
            .prepare(
                `SELECT
                    hour_unix,
                    total_minutes,
                    operational_minutes,
                    degraded_minutes,
                    down_minutes,
                    restart_count,
                    first_minute_unix
                 FROM uptime_hourly
                 WHERE hour_unix >= ?
                 ORDER BY hour_unix ASC`,
            )
            .bind(sinceUnix)
            .all<UptimeHourlyDbRow>(),
    ]);

    const hourMap = new Map<number, UptimeHourlyDbRow>();
    for (const row of hourlyResult.results ?? []) {
        hourMap.set(Number(row.hour_unix), {
            hour_unix: Number(row.hour_unix),
            total_minutes: Number(row.total_minutes),
            operational_minutes: Number(row.operational_minutes),
            degraded_minutes: Number(row.degraded_minutes),
            down_minutes: Number(row.down_minutes),
            restart_count: Number(row.restart_count ?? 0),
            first_minute_unix: Number(row.first_minute_unix),
        });
    }

    const buckets: AdminUptimeBucket[] = [];
    let totalExpected = 0;
    let totalOnline = 0;
    let totalDowntime = 0;

    for (let i = 0; i < numBuckets; i++) {
        const bStart = sinceUnix + i * bucketSecs;
        const bEnd = bStart + bucketSecs;

        let expMins = 0;
        let onMins = 0;
        let degMins = 0;
        let downMins = 0;
        let restarts = 0;

        for (let h = bStart; h < bEnd; h += 3600) {
            const row = hourMap.get(h);
            if (!row || row.total_minutes <= 0) {
                continue;
            }
            expMins += row.total_minutes;
            onMins += row.operational_minutes;
            degMins += row.degraded_minutes;
            downMins += row.down_minutes;
            restarts += row.restart_count;
        }

        const classified = classifyD1Bucket(expMins, onMins, degMins, downMins, isDaily);
        if (expMins > 0) {
            totalExpected += expMins;
            totalOnline += Math.min(expMins, onMins);
            totalDowntime += classified.downtimeMinutes;
        }

        buckets.push({
            start_unix: bStart,
            end_unix: bEnd,
            label: isDaily ? formatUtcDay(bStart) : formatUtcIso(bStart),
            status: classified.status,
            uptime_pct: classified.uptimePct,
            online_minutes: Math.min(expMins, onMins),
            expected_minutes: expMins,
            downtime_minutes: classified.downtimeMinutes,
            degraded_minutes: degMins,
            down_minutes: downMins,
            restart_count: restarts,
        });
    }

    const hasData = totalExpected > 0;
    let overallPct = 0;
    if (hasData) {
        if (totalDowntime === 0) {
            overallPct = 100;
        } else {
            const rawOverall = Math.round((totalOnline / totalExpected) * 10000) / 100;
            overallPct = Math.min(99.99, Math.max(0, rawOverall));
        }
    }

    const earliest = Number(earliestRow?.earliest ?? 0);
    const trackedSince = Number.isFinite(earliest) && earliest > 0 ? formatUtcIso(earliest) : undefined;

    return {
        timestamp: formatUtcIso(nowSec),
        window,
        overall_pct: overallPct,
        has_data: hasData,
        ...(trackedSince ? { tracked_since: trackedSince } : {}),
        total_downtime_minutes: totalDowntime,
        buckets,
    };
}

export function monitorStatusToPublicStatus(status: MinuteCheckStatus): PublicServiceStatus {
    if (status === "down") {
        return "outage";
    }
    if (status === "degraded") {
        return "degraded";
    }
    return "operational";
}
