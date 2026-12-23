import { definePlugin } from "nitro";
import { deleteUnusedMcpClients } from "vite-hub/auth/mcp";
import { type EnvRecord, isRecord } from "../utils/env";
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
    });
});
