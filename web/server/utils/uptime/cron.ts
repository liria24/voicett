import { eq, lt, sql } from "drizzle-orm";
import type { BatchItem } from "drizzle-orm/batch";

import { uptimeHourly, uptimeMinutes, uptimeMonitorState } from "../../databases/default";
import { executeDrizzleBatch, readAffectedRows, resolveAppDatabase, toAppDatabase } from "../d1";
import type { D1DatabaseLike, D1PreparedStatementLike, VoicettDatabaseInput } from "../d1";
import { readEnvString } from "../env";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../voicett/transport";
import { probeBotHealth } from "./probe";
import type { MinuteCheckReason, MinuteCheckStatus } from "./probe";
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
    db: VoicettDatabaseInput,
): Promise<UptimeMonitorStateRow | null> {
    const appDb = toAppDatabase(db);
    const [row] = await appDb
        .select({
            lastMinuteUnix: uptimeMonitorState.lastMinuteUnix,
            lastStatus: uptimeMonitorState.lastStatus,
            lastReason: uptimeMonitorState.lastReason,
            lastBootId: uptimeMonitorState.lastBootId,
            lastCheckedAt: uptimeMonitorState.lastCheckedAt,
            lastLatencyMs: uptimeMonitorState.lastLatencyMs,
        })
        .from(uptimeMonitorState)
        .where(eq(uptimeMonitorState.id, 1))
        .limit(1);

    if (!row) {
        return null;
    }

    const lastMinuteUnix = Number(row.lastMinuteUnix ?? 0);
    const lastCheckedAt = Number(row.lastCheckedAt ?? 0);
    if (!Number.isFinite(lastMinuteUnix) || lastMinuteUnix <= 0) {
        return null;
    }

    return {
        last_minute_unix: lastMinuteUnix,
        last_status: normalizeMinuteStatus(row.lastStatus),
        last_reason: normalizeMinuteReason(row.lastReason),
        last_boot_id:
            typeof row.lastBootId === "string" && row.lastBootId.trim() !== ""
                ? row.lastBootId
                : null,
        last_checked_at: Number.isFinite(lastCheckedAt) ? lastCheckedAt : lastMinuteUnix,
        last_latency_ms:
            typeof row.lastLatencyMs === "number" && Number.isFinite(row.lastLatencyMs)
                ? row.lastLatencyMs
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
    const db = resolveAppDatabase(env);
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
        .insert(uptimeMinutes)
        .values({
            minuteUnix,
            status: finalStatus,
            reason: finalReason,
            bootId: probe.bootId,
            latencyMs: probe.latencyMs,
            checkedAt,
        })
        .onConflictDoNothing();

    const inserted = readAffectedRows(insertRes) > 0;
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

    // O(1) incremental hourly rollup: safe because `ON CONFLICT DO NOTHING` into `uptime_minutes`
    // guarantees each `minute_unix` reaches this step at most once.
    const rollupStmt = db
        .insert(uptimeHourly)
        .values({
            hourUnix,
            totalMinutes: 1,
            operationalMinutes: opInc,
            degradedMinutes: degInc,
            downMinutes: downInc,
            restartCount: restartInc,
            firstMinuteUnix: minuteUnix,
        })
        .onConflictDoUpdate({
            target: uptimeHourly.hourUnix,
            set: {
                totalMinutes: sql`${uptimeHourly.totalMinutes} + 1`,
                operationalMinutes: sql`${uptimeHourly.operationalMinutes} + excluded.operational_minutes`,
                degradedMinutes: sql`${uptimeHourly.degradedMinutes} + excluded.degraded_minutes`,
                downMinutes: sql`${uptimeHourly.downMinutes} + excluded.down_minutes`,
                restartCount: sql`${uptimeHourly.restartCount} + excluded.restart_count`,
                firstMinuteUnix: sql`MIN(${uptimeHourly.firstMinuteUnix}, excluded.first_minute_unix)`,
            },
        });

    // Advance monitor state while preserving last known boot_id across outages.
    const stateStmt = db
        .insert(uptimeMonitorState)
        .values({
            id: 1,
            lastMinuteUnix: minuteUnix,
            lastStatus: finalStatus,
            lastReason: finalReason,
            lastBootId: probe.bootId,
            lastCheckedAt: checkedAt,
            lastLatencyMs: probe.latencyMs,
        })
        .onConflictDoUpdate({
            target: uptimeMonitorState.id,
            set: {
                lastMinuteUnix: sql`CASE
                    WHEN excluded.last_minute_unix >= ${uptimeMonitorState.lastMinuteUnix} THEN excluded.last_minute_unix
                    ELSE ${uptimeMonitorState.lastMinuteUnix}
                END`,
                lastStatus: sql`CASE
                    WHEN excluded.last_minute_unix >= ${uptimeMonitorState.lastMinuteUnix} THEN excluded.last_status
                    ELSE ${uptimeMonitorState.lastStatus}
                END`,
                lastReason: sql`CASE
                    WHEN excluded.last_minute_unix >= ${uptimeMonitorState.lastMinuteUnix} THEN excluded.last_reason
                    ELSE ${uptimeMonitorState.lastReason}
                END`,
                lastBootId: sql`CASE
                    WHEN excluded.last_minute_unix >= ${uptimeMonitorState.lastMinuteUnix} AND excluded.last_boot_id IS NOT NULL THEN excluded.last_boot_id
                    ELSE ${uptimeMonitorState.lastBootId}
                END`,
                lastCheckedAt: sql`CASE
                    WHEN excluded.last_minute_unix >= ${uptimeMonitorState.lastMinuteUnix} THEN excluded.last_checked_at
                    ELSE ${uptimeMonitorState.lastCheckedAt}
                END`,
                lastLatencyMs: sql`CASE
                    WHEN excluded.last_minute_unix >= ${uptimeMonitorState.lastMinuteUnix} THEN excluded.last_latency_ms
                    ELSE ${uptimeMonitorState.lastLatencyMs}
                END`,
            },
        });

    const crossedHour =
        prevState === null ||
        Math.floor(prevState.last_minute_unix / 3600) !== Math.floor(minuteUnix / 3600) ||
        minuteUnix % 3600 === 0;
    const crossedDay =
        prevState === null ||
        Math.floor(prevState.last_minute_unix / 86400) !== Math.floor(minuteUnix / 86400) ||
        minuteUnix % 86400 === 0;

    const batchStatements: BatchItem<"sqlite">[] = [rollupStmt, stateStmt];
    if (crossedHour) {
        batchStatements.push(
            db
                .delete(uptimeMinutes)
                .where(lt(uptimeMinutes.minuteUnix, minuteUnix - MINUTE_RETENTION_SECONDS)),
        );
    }
    if (crossedDay) {
        batchStatements.push(
            db
                .delete(uptimeHourly)
                .where(lt(uptimeHourly.hourUnix, hourUnix - HOURLY_RETENTION_SECONDS)),
        );
    }

    await executeDrizzleBatch(db, batchStatements);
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
 * Targets tables owned by `@vite-hub/auth` directly via the raw D1 binding.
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
