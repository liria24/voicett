import { definePlugin } from "nitro";
import { deleteUnusedMcpClients } from "vite-hub/auth/mcp";
import { type EnvRecord, isRecord } from "../utils/env";
import { fetchSourceControlPackagesSnapshot } from "../utils/package-audit";
import { fetchSourceControlSnapshot, resolveSourceControlConfig } from "../utils/source-control-client";
import {
    pruneExpiredAuthRows,
    readD1Database,
    runUptimeCronCheck,
} from "../utils/uptime-monitor";

export default definePlugin((nitro) => {
    nitro.hooks.hook("cloudflare:scheduled", async ({ controller, env }) => {
        const envRecord: EnvRecord = isRecord(env) ? env : {};
        try {
            const result = await runUptimeCronCheck(envRecord, {
                scheduledTimeMs: controller.scheduledTime,
            });
            if (result.crossedDayBoundary) {
                const db = readD1Database(envRecord);
                if (db) {
                    await pruneExpiredAuthRows(db, controller.scheduledTime);
                }
                await deleteUnusedMcpClients().catch((err: unknown) => {
                    console.warn("[uptime-cron] failed to prune unused MCP OAuth clients", err);
                });
            }
        } catch (err) {
            console.error("[uptime-cron] failed to record scheduled health check", err);
        }

        // Proactively keep the D1 + Edge Source Control cache warm so SSR loads instantaneously.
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
                }).catch((err: unknown) => {
                    console.warn("[uptime-cron] source-control cache warmup failed", err);
                });
            }

            if (hour % 6 === 0 && minute === 5) {
                await fetchSourceControlPackagesSnapshot(envRecord, {
                    refresh: true,
                    nowMs: controller.scheduledTime,
                }).catch((err: unknown) => {
                    console.warn("[uptime-cron] package-audit cache warmup failed", err);
                });
            }
        }
    });
});
