import { and, eq, gte, sql } from "drizzle-orm";

import { uptimeMinutes } from "../../databases/default";
import type { VoicettDatabase } from "../d1";
import type { EnvRecord } from "../env";
import { resolveOpenIncidentsByFingerprint } from "../security-store";
import type { SecurityMonitorStateRow } from "../security-store";
import type { RunUptimeCronResult } from "../uptime-monitor";
import type { FetchLike } from "../voicett/transport";
import { RESTART_LOOP_THRESHOLD, RESTART_LOOP_WINDOW_SEC } from "./types";
import type { TriggerFn } from "./types";

const CONSECUTIVE_DOWN_THRESHOLD = 2;
const CONSECUTIVE_DISCONNECTED_THRESHOLD = 3;

export async function countRecentRestarts(db: VoicettDatabase, sinceUnix: number): Promise<number> {
    try {
        const [row] = await db
            .select({ cnt: sql<number>`COUNT(*)`.as("cnt") })
            .from(uptimeMinutes)
            .where(
                and(gte(uptimeMinutes.minuteUnix, sinceUnix), eq(uptimeMinutes.reason, "restart")),
            );
        return Number(row?.cnt ?? 0);
    } catch {
        return 0;
    }
}

export async function checkUptimeAnomalies(params: {
    db: VoicettDatabase;
    env: EnvRecord;
    state: SecurityMonitorStateRow;
    uptimeResult: RunUptimeCronResult;
    nowSec: number;
    fetchImpl?: FetchLike;
    trigger: TriggerFn;
}): Promise<{ stateChanged: boolean; resolved: number }> {
    const { db, env, state, uptimeResult, nowSec, fetchImpl, trigger } = params;
    const prevDown = state.consecutive_down_minutes;
    const prevDisc = state.consecutive_disconnected_minutes;
    const status = uptimeResult.status;
    const reason = uptimeResult.reason;
    let resolved = 0;

    if (status === "down") {
        state.consecutive_down_minutes += 1;
        state.consecutive_disconnected_minutes = 0;
        if (state.consecutive_down_minutes >= CONSECUTIVE_DOWN_THRESHOLD) {
            await trigger(
                {
                    fingerprint: "uptime:outage",
                    category: "infra_anomaly",
                    severity: "critical",
                    title: `voicett bot is down (${state.consecutive_down_minutes} consecutive minutes)`,
                    description: `Health probe failed consecutively (${reason ?? "unreachable"}). Check Railway deployment and container logs.`,
                    evidence: {
                        reason: reason ?? "unreachable",
                        consecutive_minutes: state.consecutive_down_minutes,
                    },
                },
                { source: "infra", eventType: "uptime_outage" },
            );
        }
    } else {
        if (prevDown >= CONSECUTIVE_DOWN_THRESHOLD) {
            resolved += await resolveOpenIncidentsByFingerprint(
                env,
                "uptime:outage",
                "Bot health probe recovered.",
                { nowSec, fetchImpl },
            );
        }
        state.consecutive_down_minutes = 0;

        if (status === "degraded" && reason === "discord_disconnected") {
            state.consecutive_disconnected_minutes += 1;
            if (state.consecutive_disconnected_minutes >= CONSECUTIVE_DISCONNECTED_THRESHOLD) {
                await trigger(
                    {
                        fingerprint: "uptime:discord_disconnected",
                        category: "infra_anomaly",
                        severity: "high",
                        title: `Discord gateway disconnected (${state.consecutive_disconnected_minutes}m)`,
                        description:
                            "HTTP health endpoint responded, but the Discord bot module reported disconnected state.",
                        evidence: {
                            consecutive_minutes: state.consecutive_disconnected_minutes,
                        },
                    },
                    { source: "infra", eventType: "discord_disconnected" },
                );
            }
        } else {
            if (prevDisc >= CONSECUTIVE_DISCONNECTED_THRESHOLD) {
                resolved += await resolveOpenIncidentsByFingerprint(
                    env,
                    "uptime:discord_disconnected",
                    "Discord gateway connectivity recovered.",
                    { nowSec, fetchImpl },
                );
            }
            state.consecutive_disconnected_minutes = 0;
        }

        if (reason === "restart") {
            const restartCount = await countRecentRestarts(db, nowSec - RESTART_LOOP_WINDOW_SEC);
            if (restartCount >= RESTART_LOOP_THRESHOLD) {
                await trigger(
                    {
                        fingerprint: "uptime:restart_loop",
                        category: "infra_anomaly",
                        severity: "high",
                        title: `Bot restart loop detected (${restartCount} restarts in 30m)`,
                        description:
                            "Multiple boot_id transitions observed within 30 minutes. Possible OOM crash loop or DoS impact.",
                        evidence: {
                            restarts_30m: restartCount,
                            boot_id: uptimeResult.bootId ?? undefined,
                        },
                    },
                    { source: "infra", eventType: "restart_loop" },
                );
            }
        }
    }

    const stateChanged =
        state.consecutive_down_minutes !== prevDown ||
        state.consecutive_disconnected_minutes !== prevDisc;

    return { stateChanged, resolved };
}
