import type {
    AdminUptimeBucket,
    AdminUptimeResponse,
    BootMode,
    PublicServiceStatus,
    UptimeStatus,
    UptimeWindow,
} from "../../shared/types/voicett";
import { type EnvRecord, isRecord, readEnvString } from "./env";
import type { FetchLike } from "./voicett-client";

export const UPTIME_PROBE_TIMEOUT_MS = 5_000;
export const UPTIME_RETRY_DELAY_MS = 5_000;
export const UPTIME_STARTUP_RETRY_DELAY_MS = 2_000;
export const UPTIME_PROBE_MAX_RETRIES = 2;
export const UPTIME_STARTUP_MAX_RETRIES = 4;
export const UPTIME_PROBE_MAX_RETRY_BUDGET_MS = 20_000;
const MIN_RETRY_ATTEMPT_WINDOW_MS = 1_000;
export const CRON_WARMUP_BUDGET_MS = 18_000;
export const CRON_SOURCE_CONTROL_WARMUP_MINUTE_MOD = 3;
export const CRON_PACKAGE_AUDIT_WARMUP_MINUTE = 7;
const MINUTE_RETENTION_SECONDS = 96 * 3600; // 4 days (covers 72h + safe buffer)
const HOURLY_RETENTION_SECONDS = 95 * 86400; // 95 days (covers 90d + safe buffer)

export type MinuteCheckStatus = "operational" | "degraded" | "down";
export type MinuteCheckReason =
    | "handoff"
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

export interface D1BatchResult<T = Record<string, unknown>> {
    results?: T[];
    success?: boolean;
    meta?: D1RunMeta;
}

export interface D1PreparedStatementLike {
    bind(...values: unknown[]): D1PreparedStatementLike;
    first<T = Record<string, unknown>>(): Promise<T | null>;
    all<T = Record<string, unknown>>(): Promise<D1AllResult<T>>;
    run(): Promise<D1RunResult>;
}

export interface D1DatabaseLike {
    prepare(query: string): D1PreparedStatementLike;
    batch?<T = Record<string, unknown>>(
        statements: readonly D1PreparedStatementLike[],
    ): Promise<D1BatchResult<T>[]>;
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
    bootMode: BootMode | null;
    draining: boolean;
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
    startupRetryDelayMs?: number;
    maxRetries?: number;
    maxStartupRetries?: number;
    maxRetryBudgetMs?: number;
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
    crossedDayBoundary?: boolean;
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
    bootMode: BootMode | null;
    draining: boolean;
    latencyMs: number | null;
}

function normalizeBootMode(raw: unknown): BootMode | null {
    if (
        raw === "cold" ||
        raw === "handoff_pending" ||
        raw === "handoff_resumed" ||
        raw === "handoff_fallback"
    ) {
        return raw;
    }
    return null;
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
            await res.body?.cancel().catch(() => undefined);
            return {
                ok: false,
                httpStatus: res.status,
                discordConnected: false,
                bootId: null,
                bootMode: null,
                draining: false,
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
                bootMode: null,
                draining: false,
                latencyMs: null,
            };
        }

        if (!isRecord(raw)) {
            return {
                ok: false,
                httpStatus: res.status,
                discordConnected: false,
                bootId: null,
                bootMode: null,
                draining: false,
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
                bootMode: null,
                draining: false,
                latencyMs: null,
            };
        }

        const modules = isRecord(raw.modules) ? raw.modules : null;
        const discordConnected = modules ? modules.voicett !== false : true;
        const bootId =
            typeof raw.boot_id === "string" && raw.boot_id.trim() !== ""
                ? raw.boot_id.trim()
                : null;
        const bootMode = normalizeBootMode(raw.boot_mode);
        const draining = raw.draining === true;

        return {
            ok: true,
            httpStatus: res.status,
            discordConnected,
            bootId,
            bootMode,
            draining,
            latencyMs,
        };
    } catch {
        return {
            ok: false,
            httpStatus: null,
            discordConnected: false,
            bootId: null,
            bootMode: null,
            draining: false,
            latencyMs: null,
        };
    } finally {
        clearTimeout(timer);
    }
}

interface RetryDecision {
    kind: "slow" | "fast";
    delayMs: number;
}

function classifyRetryForAttempt(
    attempt: SingleProbeAttempt,
    retryDelayMs: number,
    startupRetryDelayMs: number,
): RetryDecision | null {
    if (!attempt.ok) {
        return { kind: "slow", delayMs: retryDelayMs };
    }
    if (!attempt.discordConnected) {
        // Old container closing Gateway for cutover needs full swap delay; new container
        // waiting on OpenGateway/RESUME settles in ~0.5-1.5s.
        return attempt.draining
            ? { kind: "slow", delayMs: retryDelayMs }
            : { kind: "fast", delayMs: startupRetryDelayMs };
    }
    if (attempt.bootMode === "handoff_pending") {
        // Wait briefly for Discord RESUMED + Voice WS reattach (Attempt 1 up to 5s -> Attempt 2 ~1.5s)
        // to finalize boot_mode.
        return { kind: "fast", delayMs: startupRetryDelayMs };
    }
    return null;
}

/**
 * Probes the voicett bot `/health` endpoint with separate bounded slow/fast retry caps and a total
 * wall-clock elapsed budget (HTTP attempts + retry sleeps <= 20s) covering transient network blips,
 * Railway Volume deploy swaps (~3-8s), OpenGateway startup, and Voice WS re-attach (~0.5-7s)
 * while guaranteeing hard-outage checks never overrun the 60s Cloudflare Cron interval.
 * Normal steady-state checks (including active utterance drains where `draining: true` and
 * `modules.voicett: true`) return immediately on the first attempt with zero extra latency.
 */
export async function probeBotHealth(
    baseUrl: string,
    options?: {
        fetchImpl?: FetchLike;
        sleepImpl?: (ms: number) => Promise<void>;
        nowFn?: () => number;
        timeoutMs?: number;
        retryDelayMs?: number;
        startupRetryDelayMs?: number;
        maxRetries?: number;
        maxStartupRetries?: number;
        maxRetryBudgetMs?: number;
    },
): Promise<HealthProbeOutcome> {
    const fetchImpl = options?.fetchImpl ?? fetch;
    const sleepImpl = options?.sleepImpl ?? defaultSleep;
    const nowFn = options?.nowFn ?? Date.now;
    const timeoutMs = options?.timeoutMs ?? UPTIME_PROBE_TIMEOUT_MS;
    const retryDelayMs = options?.retryDelayMs ?? UPTIME_RETRY_DELAY_MS;
    const startupRetryDelayMs = options?.startupRetryDelayMs ?? UPTIME_STARTUP_RETRY_DELAY_MS;
    const maxSlowRetries = Math.max(0, Math.trunc(options?.maxRetries ?? UPTIME_PROBE_MAX_RETRIES));
    const maxFastRetries =
        options?.maxStartupRetries !== undefined
            ? Math.max(0, Math.trunc(options.maxStartupRetries))
            : options?.maxRetries !== undefined
              ? maxSlowRetries
              : UPTIME_STARTUP_MAX_RETRIES;
    const maxRetryBudgetMs = Math.max(
        0,
        Math.trunc(options?.maxRetryBudgetMs ?? UPTIME_PROBE_MAX_RETRY_BUDGET_MS),
    );
    const normalizedBase = baseUrl.replace(/\/+$/, "");

    const probeStartMs = nowFn();
    let attempt = await attemptHealthProbe(normalizedBase, fetchImpl, timeoutMs, nowFn);
    let retried = false;
    let slowRetries = 0;
    let fastRetries = 0;
    let totalRetryDelayMs = 0;

    for (;;) {
        const decision = classifyRetryForAttempt(attempt, retryDelayMs, startupRetryDelayMs);
        if (decision === null) {
            break;
        }
        if (decision.kind === "slow" && slowRetries >= maxSlowRetries) {
            break;
        }
        if (decision.kind === "fast" && fastRetries >= maxFastRetries) {
            break;
        }
        const delayMs = Math.max(0, decision.delayMs);
        const wallElapsedMs = Math.max(0, nowFn() - probeStartMs);
        const effectiveElapsedMs = Math.max(totalRetryDelayMs, wallElapsedMs);
        const minAttemptWindowMs =
            wallElapsedMs > 0 ? Math.min(timeoutMs, MIN_RETRY_ATTEMPT_WINDOW_MS) : 0;
        if (effectiveElapsedMs + delayMs + minAttemptWindowMs > maxRetryBudgetMs) {
            break;
        }
        if (decision.kind === "slow") {
            slowRetries++;
        } else {
            fastRetries++;
        }
        totalRetryDelayMs += delayMs;
        retried = true;
        if (delayMs > 0) {
            await sleepImpl(delayMs);
        }
        const elapsedAfterSleepMs = Math.max(0, nowFn() - probeStartMs);
        if (elapsedAfterSleepMs > 0 && elapsedAfterSleepMs >= maxRetryBudgetMs) {
            break;
        }
        const attemptTimeoutMs =
            elapsedAfterSleepMs > 0
                ? Math.min(timeoutMs, Math.max(1, maxRetryBudgetMs - elapsedAfterSleepMs))
                : timeoutMs;
        attempt = await attemptHealthProbe(normalizedBase, fetchImpl, attemptTimeoutMs, nowFn);
    }

    if (!attempt.ok) {
        return {
            kind: "down",
            reason: attempt.httpStatus !== null ? "http_error" : "unreachable",
            bootId: null,
            bootMode: null,
            draining: false,
            latencyMs: null,
            retried,
        };
    }

    if (!attempt.discordConnected) {
        return {
            kind: "degraded",
            reason: "discord_disconnected",
            bootId: attempt.bootId,
            bootMode: attempt.bootMode,
            draining: attempt.draining,
            latencyMs: attempt.latencyMs,
            retried,
        };
    }

    return {
        kind: "operational",
        reason: null,
        bootId: attempt.bootId,
        bootMode: attempt.bootMode,
        draining: attempt.draining,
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
        raw === "handoff" ||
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
 * - Comparing opaque `boot_id` against the previous healthy check catches mid-minute restarts:
 *   - Seamless Gateway Session Handoff deploys (`boot_mode === "handoff_resumed"`) preserve VC
 *     membership and utterances without interruption, so they stay `operational` (`reason = "handoff"`).
 *   - Disruptive restarts (`cold` crashes/OOM, `handoff_fallback` on INVALID_SESSION or VC leave+rejoin,
 *     unresolved `handoff_pending`, or legacy binaries omitting `boot_mode`) mark that minute as
 *     `degraded` (`reason = "restart"`).
 * - Duplicate triggers for the same UTC minute are ignored (`INSERT OR IGNORE`) and hourly rollups
 *   increment atomically in O(1), preventing double-counting or retroactive drift.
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
    if (prevState !== null && prevState.last_minute_unix === minuteUnix) {
        return {
            recorded: false,
            skipped: "duplicate_minute",
            minuteUnix,
            status: prevState.last_status,
            reason: prevState.last_reason,
            bootId: prevState.last_boot_id,
            latencyMs: prevState.last_latency_ms,
            retried: false,
        };
    }

    const probe = await probeBotHealth(baseUrl, {
        fetchImpl: options?.fetchImpl,
        sleepImpl: options?.sleepImpl,
        nowFn,
        timeoutMs: options?.probeTimeoutMs,
        retryDelayMs: options?.retryDelayMs,
        startupRetryDelayMs: options?.startupRetryDelayMs,
        maxRetries: options?.maxRetries,
        maxStartupRetries: options?.maxStartupRetries,
        maxRetryBudgetMs: options?.maxRetryBudgetMs,
    });

    const checkedAt = Math.floor(nowFn() / 1000);

    let finalStatus: MinuteCheckStatus = probe.kind;
    let finalReason: MinuteCheckReason = probe.reason;

    const bootChanged =
        probe.kind === "operational" &&
        prevState !== null &&
        prevState.last_status !== "down" &&
        prevState.last_boot_id !== null &&
        probe.bootId !== null &&
        prevState.last_boot_id !== probe.bootId;

    if (bootChanged) {
        if (probe.bootMode === "handoff_resumed") {
            finalStatus = "operational";
            finalReason = "handoff";
        } else {
            finalStatus = "degraded";
            finalReason = "restart";
        }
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

    const opInc = finalStatus === "operational" ? 1 : 0;
    const degInc = finalStatus === "degraded" ? 1 : 0;
    const downInc = finalStatus === "down" ? 1 : 0;
    const restartInc = finalReason === "restart" ? 1 : 0;

    // O(1) incremental hourly rollup: safe because `INSERT OR IGNORE` into `uptime_minutes`
    // guarantees each `minute_unix` reaches this step at most once.
    const rollupStmt = db
        .prepare(
            `INSERT INTO uptime_hourly (
                hour_unix,
                total_minutes,
                operational_minutes,
                degraded_minutes,
                down_minutes,
                restart_count,
                first_minute_unix
            ) VALUES (?, 1, ?, ?, ?, ?, ?)
            ON CONFLICT(hour_unix) DO UPDATE SET
                total_minutes = uptime_hourly.total_minutes + 1,
                operational_minutes = uptime_hourly.operational_minutes + excluded.operational_minutes,
                degraded_minutes = uptime_hourly.degraded_minutes + excluded.degraded_minutes,
                down_minutes = uptime_hourly.down_minutes + excluded.down_minutes,
                restart_count = uptime_hourly.restart_count + excluded.restart_count,
                first_minute_unix = MIN(uptime_hourly.first_minute_unix, excluded.first_minute_unix)`,
        )
        .bind(hourUnix, opInc, degInc, downInc, restartInc, minuteUnix);

    // Advance monitor state while preserving last known boot_id across outages.
    const stateStmt = db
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
        .bind(minuteUnix, finalStatus, finalReason, probe.bootId, checkedAt, probe.latencyMs);

    const crossedHour =
        prevState === null ||
        Math.floor(prevState.last_minute_unix / 3600) !== Math.floor(minuteUnix / 3600) ||
        minuteUnix % 3600 === 0;
    const crossedDay =
        prevState === null ||
        Math.floor(prevState.last_minute_unix / 86400) !== Math.floor(minuteUnix / 86400) ||
        minuteUnix % 86400 === 0;

    const batchStatements: D1PreparedStatementLike[] = [rollupStmt, stateStmt];
    if (crossedHour) {
        batchStatements.push(
            db
                .prepare(`DELETE FROM uptime_minutes WHERE minute_unix < ?`)
                .bind(minuteUnix - MINUTE_RETENTION_SECONDS),
        );
    }
    if (crossedDay) {
        batchStatements.push(
            db
                .prepare(`DELETE FROM uptime_hourly WHERE hour_unix < ?`)
                .bind(hourUnix - HOURLY_RETENTION_SECONDS),
        );
    }

    if (typeof db.batch === "function") {
        await db.batch(batchStatements);
    } else {
        for (const stmt of batchStatements) {
            await stmt.run();
        }
    }

    adminUptimeCache.clear();

    return {
        recorded: true,
        minuteUnix,
        status: finalStatus,
        reason: finalReason,
        bootId: probe.bootId,
        latencyMs: probe.latencyMs,
        retried: probe.retried,
        crossedDayBoundary: crossedDay,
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

    const earliestStmt = db.prepare(
        `SELECT first_minute_unix AS earliest FROM uptime_hourly ORDER BY hour_unix ASC LIMIT 1`,
    );
    const hourlyStmt = db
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
        .bind(sinceUnix);

    let earliestRow: EarliestDbRow | null;
    let hourlyRows: UptimeHourlyDbRow[];

    if (typeof db.batch === "function") {
        const [earliestRes, hourlyRes] = await db.batch([earliestStmt, hourlyStmt]);
        earliestRow = (earliestRes?.results?.[0] as EarliestDbRow | undefined) ?? null;
        hourlyRows = (hourlyRes?.results as UptimeHourlyDbRow[] | undefined) ?? [];
    } else {
        const [eRow, hRes] = await Promise.all([
            earliestStmt.first<EarliestDbRow>(),
            hourlyStmt.all<UptimeHourlyDbRow>(),
        ]);
        earliestRow = eRow;
        hourlyRows = hRes.results ?? [];
    }

    const hourMap = new Map<number, UptimeHourlyDbRow>();
    for (const row of hourlyRows) {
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

const ADMIN_UPTIME_CACHE_TTL_MS = 30_000;
const adminUptimeCache = new Map<UptimeWindow, { value: AdminUptimeResponse; expiresAt: number }>();

export function resetAdminUptimeCacheForTest(): void {
    adminUptimeCache.clear();
}

/**
 * Short-TTL per-isolate cache wrapper over `queryD1UptimeSnapshot` so 30s admin dashboard
 * polling avoids repeated 90d D1 range scans while still honoring explicit `?refresh=1`.
 */
export async function queryCachedAdminUptimeSnapshot(
    db: D1DatabaseLike,
    window: UptimeWindow,
    options?: { refresh?: boolean; nowMs?: number },
): Promise<AdminUptimeResponse> {
    const nowMs = options?.nowMs ?? Date.now();
    if (!options?.refresh) {
        const hit = adminUptimeCache.get(window);
        if (hit && hit.expiresAt > nowMs) {
            return hit.value;
        }
    }
    const snapshot = await queryD1UptimeSnapshot(db, window, nowMs);
    adminUptimeCache.set(window, {
        value: snapshot,
        expiresAt: nowMs + ADMIN_UPTIME_CACHE_TTL_MS,
    });
    return snapshot;
}

export interface CronWarmupPlan {
    runSourceControlWarmup: boolean;
    runPackageAuditWarmup: boolean;
    skippedReason?: "bot_down" | "budget_exceeded";
}

/**
 * Schedules heavy Source Control (10m) and Package Audit (6h) warmups staggered off `:00` / `:05`
 * so `00:00 UTC` daily pruning and 5m Go polls never collide, and skips non-essential warmups
 * when the bot probe failed or consumed a large share of the 60s Cron tick budget.
 */
export function planScheduledCronWarmups(params: {
    scheduledTimeMs: number;
    elapsedMs: number;
    uptimeResult?: RunUptimeCronResult;
    warmupBudgetMs?: number;
}): CronWarmupPlan {
    if (params.uptimeResult?.status === "down") {
        return {
            runSourceControlWarmup: false,
            runPackageAuditWarmup: false,
            skippedReason: "bot_down",
        };
    }
    const budgetMs = params.warmupBudgetMs ?? CRON_WARMUP_BUDGET_MS;
    if (params.elapsedMs >= budgetMs) {
        return {
            runSourceControlWarmup: false,
            runPackageAuditWarmup: false,
            skippedReason: "budget_exceeded",
        };
    }

    const scheduledDate = new Date(params.scheduledTimeMs);
    const minute = scheduledDate.getUTCMinutes();
    const hour = scheduledDate.getUTCHours();

    return {
        runSourceControlWarmup: minute % 10 === CRON_SOURCE_CONTROL_WARMUP_MINUTE_MOD,
        runPackageAuditWarmup: hour % 6 === 0 && minute === CRON_PACKAGE_AUDIT_WARMUP_MINUTE,
    };
}

const RATE_LIMIT_RETENTION_MS = 24 * 3600 * 1000;

/**
 * Prunes expired Better Auth / OAuth / rate_limit rows (epoch milliseconds) using the
 * expiry indexes so D1 storage stays bounded without full-table scans.
 */
export async function pruneExpiredAuthRows(db: D1DatabaseLike, nowMs = Date.now()): Promise<void> {
    const rateLimitCutoff = nowMs - RATE_LIMIT_RETENTION_MS;
    const statements: D1PreparedStatementLike[] = [
        db.prepare(`DELETE FROM session WHERE expires_at < ?`).bind(nowMs),
        db.prepare(`DELETE FROM verification WHERE expires_at < ?`).bind(nowMs),
        db
            .prepare(`DELETE FROM oauth_access_token WHERE expires_at IS NOT NULL AND expires_at < ?`)
            .bind(nowMs),
        db
            .prepare(`DELETE FROM oauth_refresh_token WHERE expires_at IS NOT NULL AND expires_at < ?`)
            .bind(nowMs),
        db.prepare(`DELETE FROM oauth_client_assertion WHERE expires_at < ?`).bind(nowMs),
        db.prepare(`DELETE FROM rate_limit WHERE last_request < ?`).bind(rateLimitCutoff),
    ];

    if (typeof db.batch === "function") {
        try {
            await db.batch(statements);
            return;
        } catch {
            // Fall back to best-effort per-table deletes if any table is absent in local/test DBs.
        }
    }

    for (const stmt of statements) {
        try {
            await stmt.run();
        } catch {
            // Ignore missing-table errors gracefully.
        }
    }
}
