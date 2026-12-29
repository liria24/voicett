import { SECURITY_INCIDENT_SEVERITIES } from "../../../../shared/constants/domain";
import type {
    AdminSecurityAlertConfigResponse,
    SecurityIncidentSeverity,
} from "../../../../shared/types/security";
import { normalizeEnumOrNull } from "../../../../shared/utils/text";
import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
} from "../../../utils/admin-api";
import { SecurityAlertConfigError, upsertSecurityAlertConfig } from "../../../utils/security-store";

export default defineAdminApiHandler(
    async ({ event, env, owner }): Promise<AdminSecurityAlertConfigResponse> => {
        const body = await readJsonObjectBody(event);

        const hasWebhook = body.webhook_url !== undefined;
        const hasSeverity = body.alert_min_severity !== undefined;
        if (!hasWebhook && !hasSeverity) {
            throw createAdminHttpError(
                400,
                "empty_update",
                "Provide webhook_url and/or alert_min_severity.",
            );
        }

        let webhookUrl: string | undefined;
        if (hasWebhook) {
            if (typeof body.webhook_url !== "string" || !body.webhook_url.trim()) {
                throw createAdminHttpError(
                    400,
                    "invalid_webhook_url",
                    "Webhook URL must be a non-empty Discord webhook URL.",
                );
            }
            webhookUrl = body.webhook_url.trim();
        }

        let alertMinSeverity: SecurityIncidentSeverity | undefined;
        if (hasSeverity) {
            const parsed = normalizeEnumOrNull(
                body.alert_min_severity,
                SECURITY_INCIDENT_SEVERITIES,
            );
            if (!parsed) {
                throw createAdminHttpError(
                    400,
                    "invalid_severity",
                    "Minimum alert severity must be low, medium, high, or critical.",
                );
            }
            alertMinSeverity = parsed;
        }

        try {
            return await upsertSecurityAlertConfig(
                env,
                {
                    ...(webhookUrl !== undefined ? { webhookUrl } : {}),
                    ...(alertMinSeverity !== undefined ? { alertMinSeverity } : {}),
                },
                owner.discordId,
                { event },
            );
        } catch (err) {
            if (err instanceof SecurityAlertConfigError) {
                throw createAdminHttpError(err.status, err.code, err.message);
            }
            throw err;
        }
    },
    {
        error: "alert_config_update_failed",
        message: "Unable to save security alert configuration.",
    },
);
