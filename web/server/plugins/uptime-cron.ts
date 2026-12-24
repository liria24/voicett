import { definePlugin } from "nitro";
import { deleteUnusedMcpClients } from "vite-hub/auth/mcp";
import { type EnvRecord, isRecord } from "../utils/env";
import { fetchSourceControlPackagesSnapshot } from "../utils/package-audit";
import { runSecurityCronChecks } from "../utils/security-cron";
import { pruneExpiredSecurityRows } from "../utils/security-store";
import {
    fetchSourceControlSnapshot,
    resolveSourceControlConfig,
} from "../utils/source-control-client";
import {
    pruneExpiredAuthRows,
    readD1Database,
    runUptimeCronCheck,
} from "../utils/uptime-monitor";

export default definePlugin((nitro) => {
    nitro.hooks.hook("cloudflare:scheduled", async ({ controller, env, context }) => {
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
                if (db) {
                    await pruneExpiredAuthRows(db, controller.scheduledTime);
                    await pruneExpiredSecurityRows(
                        db,
                        Math.floor(controller.scheduledTime / 1000),
                    );
                }
                await deleteUnusedMcpClients().catch((err: unknown) => {
                    console.warn("[uptime-cron] failed to prune unused MCP OAuth clients", err);
                });
            }
        } catch (err) {
            console.error("[uptime-cron] failed to record scheduled health check", err);
        }

        if (uptimeResult?.skipped === "duplicate_minute") {
            return;
        }

        // Proactively keep the D1 + Edge Source Control cache warm so SSR loads instantaneously
        // and security cron supply-chain checks hit cache with zero extra GitHub/OSV requests.
        const scConfig = resolveSourceControlConfig(envRecord);
        if (scConfig.configured) {
            const scheduledDate = new Date(controller.scheduledTime);
            const minute = scheduledDate.getUTCMinutes();
            const hour = scheduledDate.getUTCHours();

            if (minute % 10 === 0) {
                await fetchSourceControlSnapshot(envRecord, {
                    state: "open",
                    refresh: true,
                    nowMs: controller.scheduledTime,
                    waitUntil,
                }).catch((err: unknown) => {
                    console.warn("[uptime-cron] source-control cache warmup failed", err);
                });
            }

            if (hour % 6 === 0 && minute === 5) {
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
