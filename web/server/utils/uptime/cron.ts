import { eq, lt, sql } from "drizzle-orm";
import type { BatchItem } from "drizzle-orm/batch";

import { uptimeHourly, uptimeMinutes, uptimeMonitorState } from "../../databases/default";
import { executeDrizzleBatch, readAffectedRows, resolveAppDatabase, toAppDatabase } from "../d1";
import type { VoicettDatabaseInput } from "../d1";
import { readEnvString } from "../env";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";
import { probeBotHealth } from "./probe";
import type { MinuteCheckReason, MinuteCheckStatus } from "./probe";
import { clearAdminUptimeCache } from "./snapshot";

const MINUTE_RETENTION_SECONDS = 96 * 3600; // 4 days (covers 72h + safe buffer)
const HOURLY_RETENTION_SECONDS = 95 * 86400; // 95 days (covers 90d + safe buffer)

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
