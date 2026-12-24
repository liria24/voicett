import { definePlugin } from "nitro";
import { deleteUnusedMcpClients } from "vite-hub/auth/mcp";
import { readD1Database } from "../utils/d1";
import { type EnvRecord, isRecord } from "../utils/env";
import { fetchSourceControlPackagesSnapshot } from "../utils/package-audit";
import { runSecurityCronChecks } from "../utils/security-cron";
import { pruneExpiredSecurityRows } from "../utils/security-store";
import {
    fetchSourceControlSnapshot,
    resolveSourceControlConfig,
} from "../utils/source-control-client";
import {
    planScheduledCronWarmups,
    pruneExpiredAuthRows,
    runUptimeCronCheck,
} from "../utils/uptime-monitor";

export default definePlugin((nitro) => {
    nitro.hooks.hook("cloudflare:scheduled", async ({ controller, env, context }) => {
        const tickStartedAtMs = Date.now();
        const envRecord: EnvRecord = isRecord(env) ? env : {};
        const waitUntil =
            context && typeof context.waitUntil === "function"
                ? (promise: Promise<unknown>) => context.waitUntil(promise)
                : undefined;

        let uptimeResult: Awaited<ReturnType<typeof runUptimeCronCheck>> | undefined;
        try {
            uptimeResult = await runUptimeCronCheck(envRecord, {
                scheduledTimeMs: controller.scheduledTime,
            });
            if (uptimeResult.crossedDayBoundary) {
                const db = readD1Database(envRecord);
                const maintenanceTasks: Array<{ label: string; promise: Promise<unknown> }> = [];
                if (db) {
                    maintenanceTasks.push(
                        {
                            label: "pruneExpiredAuthRows",
                            promise: pruneExpiredAuthRows(db, controller.scheduledTime),
                        },
                        {
                            label: "pruneExpiredSecurityRows",
                            promise: pruneExpiredSecurityRows(
                                db,
                                Math.floor(controller.scheduledTime / 1000),
                            ),
                        },
                    );
                }
                maintenanceTasks.push({
                    label: "deleteUnusedMcpClients",
                    promise: deleteUnusedMcpClients(),
                });

                const settled = await Promise.allSettled(maintenanceTasks.map((t) => t.promise));
                for (let i = 0; i < settled.length; i++) {
                    const outcome = settled[i];
                    const task = maintenanceTasks[i];
                    if (outcome?.status === "rejected" && task) {
                        console.warn(`[uptime-cron] ${task.label} failed`, outcome.reason);
                    }
                }
            }
        } catch (err) {
            console.error("[uptime-cron] failed to record scheduled health check", err);
        }

        if (uptimeResult?.skipped === "duplicate_minute") {
            return;
        }

        // Proactively keep the D1 + Edge Source Control cache warm on staggered minutes (:03 / :07)
        // when the uptime check stayed healthy and within elapsed wall-clock budget.
        const scConfig = resolveSourceControlConfig(envRecord);
        if (scConfig.configured) {
            const warmupPlan = planScheduledCronWarmups({
                scheduledTimeMs: controller.scheduledTime,
                elapsedMs: Date.now() - tickStartedAtMs,
                uptimeResult,
            });

            if (warmupPlan.runSourceControlWarmup) {
                await fetchSourceControlSnapshot(envRecord, {
                    state: "open",
                    refresh: true,
                    nowMs: controller.scheduledTime,
                    waitUntil,
                }).catch((err: unknown) => {
                    console.warn("[uptime-cron] source-control cache warmup failed", err);
                });
            }

            if (warmupPlan.runPackageAuditWarmup) {
                await fetchSourceControlPackagesSnapshot(envRecord, {
                    refresh: true,
                    nowMs: controller.scheduledTime,
                    waitUntil,
                }).catch((err: unknown) => {
                    console.warn("[uptime-cron] package-audit cache warmup failed", err);
                });
            }
        }

        await runSecurityCronChecks(envRecord, {
            scheduledTimeMs: controller.scheduledTime,
            uptimeResult,
            waitUntil,
        }).catch((err: unknown) => {
            console.error("[uptime-cron] security cron checks failed", err);
        });
    });
});
