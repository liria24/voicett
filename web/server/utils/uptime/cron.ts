import {
    type D1DatabaseLike,
    type D1PreparedStatementLike,
    executeD1WriteBatch,
    readD1Database,
} from "../d1";
import { type EnvRecord, readEnvString } from "../env";
import type { FetchLike } from "../voicett/transport";
import { type MinuteCheckReason, type MinuteCheckStatus, probeBotHealth } from "./probe";
import { clearAdminUptimeCache } from "./snapshot";

export const CRON_WARMUP_BUDGET_MS = 18_000;
export const CRON_SOURCE_CONTROL_WARMUP_MINUTE_MOD = 3;
export const CRON_PACKAGE_AUDIT_WARMUP_MINUTE = 7;

const MINUTE_RETENTION_SECONDS = 96 * 3600; // 4 days (covers 72h + safe buffer)
const HOURLY_RETENTION_SECONDS = 95 * 86400; // 95 days (covers 90d + safe buffer)
const RATE_LIMIT_RETENTION_MS = 24 * 3600 * 1000;

export interface UptimeMonitorStateRow {
    last_minute_unix: number;
    last_status: MinuteCheckStatus;
    last_reason: MinuteCheckReason;
    last_boot_id: string | null;
    last_checked_at: number;
    last_latency_ms: number | null;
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

export interface CronWarmupPlan {
    runSourceControlWarmup: boolean;
    runPackageAuditWarmup: boolean;
    skippedReason?: "bot_down" | "budget_exceeded";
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

    await executeD1WriteBatch(db, batchStatements);
    clearAdminUptimeCache();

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
            .prepare(
                `DELETE FROM oauth_access_token WHERE expires_at IS NOT NULL AND expires_at < ?`,
            )
            .bind(nowMs),
        db
            .prepare(
                `DELETE FROM oauth_refresh_token WHERE expires_at IS NOT NULL AND expires_at < ?`,
            )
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
