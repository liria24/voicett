import { HTTPError } from "vite-hub/server";
import { defineAdminApiHandler } from "../../../utils/admin-api";
import { scheduleWaitUntil } from "../../../utils/runtime-env";
import { readSecurityWebhookUrl, sendDiscordSecurityAlert } from "../../../utils/security-notifier";
import { recordSecurityEvent } from "../../../utils/security-store";

export default defineAdminApiHandler(
    async ({ event, env, owner }) => {
        const webhookUrl = readSecurityWebhookUrl(env);
        if (!webhookUrl) {
            throw new HTTPError({
                status: 400,
                message: "SECURITY_WEBHOOK_URL is not configured or invalid.",
                data: {
                    error: "webhook_unconfigured",
                    message: "SECURITY_WEBHOOK_URL is not configured or invalid.",
                },
            });
        }

        const nowIso = new Date().toISOString().replace(/\.\d{3}Z$/, "Z");
        const result = await sendDiscordSecurityAlert(
            env,
            {
                id: 0,
                fingerprint: "security:test_webhook",
                category: "infra_anomaly",
                severity: "medium",
                status: "open",
                title: "Security webhook test notification",
                description: `Test alert triggered manually by bot owner ${owner.name} (${owner.discordId}).`,
                evidence: {
                    triggered_by: owner.discordId,
                    channel_check: "ok",
                },
                occurrence_count: 1,
                first_seen_at: nowIso,
                last_seen_at: nowIso,
            },
            { test: true },
        );

        scheduleWaitUntil(
            event,
            recordSecurityEvent(env, {
                source: "admin_api",
                eventType: "security_webhook_test",
                severity: "info",
                actorId: owner.discordId,
                summary: result.sent
                    ? "Security Discord webhook test succeeded"
                    : `Security Discord webhook test failed (${result.error ?? "unknown"})`,
            }),
        );

        if (!result.sent) {
            throw new HTTPError({
                status: 502,
                message: `Discord webhook delivery failed (${result.error ?? "unknown"}).`,
                data: {
                    error: "webhook_delivery_failed",
                    message: `Discord webhook delivery failed (${result.error ?? "unknown"}).`,
                },
            });
        }

        return { ok: true, status: result.status };
    },
    {
        error: "webhook_test_failed",
        message: "Unable to send test webhook notification.",
    },
);
