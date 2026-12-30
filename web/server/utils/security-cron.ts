import { resolveAppDatabase, resolveRawD1Binding } from "./d1";
import type { EnvRecord } from "./env";
import { checkBetterAuthTables } from "./security-cron/auth-check";
import { checkGoSecurityAndFeedback } from "./security-cron/go-check";
import { checkRailwayAnomalies } from "./security-cron/infra-check";
import { checkSupplyChainAlerts } from "./security-cron/supply-chain-check";
import {
    GO_POLL_INTERVAL_SEC,
    INFRA_CHECK_INTERVAL_SEC,
    MAX_NOTIFICATIONS_PER_TICK,
    SC_CHECK_INTERVAL_SEC,
} from "./security-cron/types";
import type {
    RunSecurityCronOptions,
    RunSecurityCronResult,
    TriggerFn,
} from "./security-cron/types";
import { checkUptimeAnomalies } from "./security-cron/uptime-check";
import {
    readSecurityMonitorState,
    reportSecurityIncident,
    writeSecurityMonitorState,
} from "./security-store";

export type { RunSecurityCronOptions, RunSecurityCronResult } from "./security-cron/types";

/**
 * Executes layered periodic security detection inside Cloudflare Workers' scheduled cron:
 * - Every minute: uptime outage/restart-loop tracking + D1 Better Auth session/OAuth/rate_limit checks
 * - Every 5 minutes: in-memory Go /v1/admin/security counter deltas (+ conditional /feedback scan)
 * - Every 15 minutes: Railway spend/memory/deploy anomaly checks
 * - Every 30 minutes: cache-first multi-repo GitHub Security Alerts + OSV.dev check (0 registry lookups)
 */
export async function runSecurityCronChecks(
    env: EnvRecord,
    options?: RunSecurityCronOptions,
): Promise<RunSecurityCronResult> {
    const appDb = resolveAppDatabase(env);
    if (!appDb) {
        return { ran: false, skipped: "no_db", incidentsTriggered: 0, incidentsResolved: 0 };
    }
    const rawDb = resolveRawD1Binding(env);

    const nowMs = options?.scheduledTimeMs ?? (options?.nowFn ?? Date.now)();
    const nowSec = Math.floor(nowMs / 1000);
    const state = await readSecurityMonitorState(appDb);
    let stateChanged = false;
    let incidentsTriggered = 0;
    let incidentsResolved = 0;
    let notificationsSentThisTick = 0;

    const trigger: TriggerFn = async (input, eventMeta) => {
        const res = await reportSecurityIncident(
            env,
            {
                ...input,
                nowSec,
                notify: notificationsSentThisTick < MAX_NOTIFICATIONS_PER_TICK,
                fetchImpl: options?.fetchImpl,
            },
            eventMeta,
        );
        if (res.notified) {
            notificationsSentThisTick += 1;
        }
        if (!res.suppressed) {
            incidentsTriggered += 1;
        }
    };

    // 1. Uptime outage / Discord disconnection / restart loop detection (every minute)
    if (options?.uptimeResult?.recorded) {
        const uptimeOutcome = await checkUptimeAnomalies({
            db: appDb,
            env,
            state,
            uptimeResult: options.uptimeResult,
            nowSec,
            fetchImpl: options.fetchImpl,
            trigger,
        });
        if (uptimeOutcome.stateChanged) {
            stateChanged = true;
        }
        incidentsResolved += uptimeOutcome.resolved;
    }

    // 2. Better Auth D1 tables: session, oauth_client (MCP DCR), rate_limit (every minute)
    if (
        rawDb &&
        (await checkBetterAuthTables(rawDb, appDb, state, nowMs, nowSec, trigger, {
            env,
            fetchImpl: options?.fetchImpl,
            waitUntil: options?.waitUntil,
        }))
    ) {
        stateChanged = true;
    }

    // 3. Go backend security counters + conditional /feedback prompt-injection scan (every 5 minutes)
    const botKnownDown = options?.uptimeResult?.status === "down";
    if (!botKnownDown && nowSec - state.last_go_poll_at >= GO_POLL_INTERVAL_SEC) {
        state.last_go_poll_at = nowSec;
        stateChanged = true;
        await checkGoSecurityAndFeedback({
            env,
            state,
            fetchImpl: options?.fetchImpl,
            botSecurityLoader: options?.botSecurityLoader,
            trigger,
        });
    }

    // 4. Railway spend / memory / deployment anomaly check + restart_loop auto-resolve (every 15 minutes)
    if (nowSec - state.last_infra_check_at >= INFRA_CHECK_INTERVAL_SEC) {
        state.last_infra_check_at = nowSec;
        stateChanged = true;
        incidentsResolved += await checkRailwayAnomalies({
            db: appDb,
            env,
            nowSec,
            fetchImpl: options?.fetchImpl,
            waitUntil: options?.waitUntil,
            trigger,
        });
    }

    // 5. Supply-chain: cache-first multi-repo GitHub Security Alerts & OSV.dev check (every 30 minutes)
    if (nowSec - state.last_sc_check_at >= SC_CHECK_INTERVAL_SEC) {
        state.last_sc_check_at = nowSec;
        stateChanged = true;
        incidentsResolved += await checkSupplyChainAlerts({
            db: appDb,
            env,
            nowMs,
            nowSec,
            fetchImpl: options?.fetchImpl,
            waitUntil: options?.waitUntil,
            sourceControlSnapshot: options?.sourceControlSnapshot,
            packagesSnapshot: options?.packagesSnapshot,
            trigger,
        });
    }

    if (stateChanged) {
        await writeSecurityMonitorState(appDb, state).catch(() => undefined);
    }

    return {
        ran: true,
        incidentsTriggered,
        incidentsResolved,
    };
}
