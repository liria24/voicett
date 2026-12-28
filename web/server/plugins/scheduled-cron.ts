import { definePlugin } from "nitro";
import { deleteUnusedMcpClients } from "vite-hub/auth/mcp";
import { runWithCloudflareEnv } from "vite-hub/env/server";

import { planScheduledCronWarmups, pruneExpiredAuthRows } from "../utils/cron-maintenance";
import { resolveAppDatabase, resolveRawD1Binding } from "../utils/d1";
import { isRecord } from "../utils/env";
import type { EnvRecord } from "../utils/env";
import { fetchSourceControlPackagesSnapshot } from "../utils/package-audit";
import { isPreviewEnvironment } from "../utils/preview-access";
import { getRuntimeEnv } from "../utils/runtime-env";
import { runSecurityCronChecks } from "../utils/security-cron";
import { pruneExpiredSecurityRows } from "../utils/security-store";
import {
    fetchSourceControlSnapshot,
    resolveSourceControlConfig,
} from "../utils/source-control-client";
import { runUptimeCronCheck } from "../utils/uptime-monitor";

export default definePlugin((nitro) => {
    nitro.hooks.hook("cloudflare:scheduled", async ({ controller, env, context }) => {
        const rawEnv: EnvRecord = isRecord(env) ? env : {};
        await runWithCloudflareEnv(rawEnv, async () => {
            const tickStartedAtMs = Date.now();
            // Project through `appEnv` + `VOICETT_OIDC` (omitting raw `DB` so every DB call
            // resolves natively through ViteHub's `useDatabase()` / `useDatabaseBinding()`).
            const cronEnv = getRuntimeEnv();
            if (isPreviewEnvironment(cronEnv)) {
                return;
            }
            const waitUntil =
                context && typeof context.waitUntil === "function"
                    ? (promise: Promise<unknown>) => context.waitUntil(promise)
                    : undefined;

            let uptimeResult: Awaited<ReturnType<typeof runUptimeCronCheck>> | undefined;
            try {
                uptimeResult = await runUptimeCronCheck(cronEnv, {
                    scheduledTimeMs: controller.scheduledTime,
                });
                if (uptimeResult.crossedDayBoundary) {
                    const appDb = resolveAppDatabase();
                    const rawDb = resolveRawD1Binding();
                    const maintenanceTasks: Array<{ label: string; promise: Promise<unknown> }> =
                        [];
                    if (rawDb) {
                        maintenanceTasks.push({
                            label: "pruneExpiredAuthRows",
                            promise: pruneExpiredAuthRows(rawDb, controller.scheduledTime),
                        });
                    }
                    if (appDb) {
                        maintenanceTasks.push({
                            label: "pruneExpiredSecurityRows",
                            promise: pruneExpiredSecurityRows(
                                appDb,
                                Math.floor(controller.scheduledTime / 1000),
                            ),
                        });
                    }
                    maintenanceTasks.push({
                        label: "deleteUnusedMcpClients",
                        promise: deleteUnusedMcpClients().then(([err]) => {
                            if (err) {
                                throw err;
                            }
                        }),
                    });

                    const settled = await Promise.allSettled(
                        maintenanceTasks.map((t) => t.promise),
                    );
                    for (let i = 0; i < settled.length; i++) {
                        const outcome = settled[i];
                        const task = maintenanceTasks[i];
                        if (outcome?.status === "rejected" && task) {
                            console.warn(`[scheduled-cron] ${task.label} failed`, outcome.reason);
                        }
                    }
                }
            } catch (err) {
                console.error("[scheduled-cron] failed to record scheduled health check", err);
            }

            if (uptimeResult?.skipped === "duplicate_minute") {
                return;
            }

            // Proactively keep the D1 + Edge Source Control cache warm on staggered minutes (:03 / :07)
            // when the uptime check stayed healthy and within elapsed wall-clock budget.
            let warmedSourceControl:
                | Awaited<ReturnType<typeof fetchSourceControlSnapshot>>
                | undefined;
            let warmedPackages:
                | Awaited<ReturnType<typeof fetchSourceControlPackagesSnapshot>>
                | undefined;
            const scConfig = resolveSourceControlConfig(cronEnv);
            if (scConfig.configured) {
                const warmupPlan = planScheduledCronWarmups({
                    scheduledTimeMs: controller.scheduledTime,
                    elapsedMs: Date.now() - tickStartedAtMs,
                    uptimeResult,
                });

                if (warmupPlan.runSourceControlWarmup) {
                    warmedSourceControl =
                        (await fetchSourceControlSnapshot(cronEnv, {
                            state: "open",
                            refresh: true,
                            nowMs: controller.scheduledTime,
                            waitUntil,
                        }).catch((err: unknown) => {
                            console.warn(
                                "[scheduled-cron] source-control cache warmup failed",
                                err,
                            );
                            return undefined;
                        })) ?? undefined;
                }

                if (warmupPlan.runPackageAuditWarmup) {
                    warmedPackages =
                        (await fetchSourceControlPackagesSnapshot(cronEnv, {
                            refresh: true,
                            nowMs: controller.scheduledTime,
                            waitUntil,
                        }).catch((err: unknown) => {
                            console.warn("[scheduled-cron] package-audit cache warmup failed", err);
                            return undefined;
                        })) ?? undefined;
                }
            }

            await runSecurityCronChecks(cronEnv, {
                scheduledTimeMs: controller.scheduledTime,
                uptimeResult,
                waitUntil,
                sourceControlSnapshot: warmedSourceControl,
                packagesSnapshot: warmedPackages,
            }).catch((err: unknown) => {
                console.error("[scheduled-cron] security cron checks failed", err);
            });
        });
    });
});
