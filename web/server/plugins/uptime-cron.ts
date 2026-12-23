import { definePlugin } from "nitro";
import { type EnvRecord, isRecord } from "../utils/env";
import { runUptimeCronCheck } from "../utils/uptime-monitor";

export default definePlugin((nitro) => {
    nitro.hooks.hook("cloudflare:scheduled", async ({ controller, env }) => {
        const envRecord: EnvRecord = isRecord(env) ? env : {};
        try {
            await runUptimeCronCheck(envRecord, {
                scheduledTimeMs: controller.scheduledTime,
            });
        } catch (err) {
            console.error("[uptime-cron] failed to record scheduled health check", err);
        }
    });
});
