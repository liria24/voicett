import type { AdminSecurityAlertConfigResponse } from "../../../../shared/types/security";
import { createAdminHttpError, defineAdminApiHandler } from "../../../utils/admin-api";
import {
    deleteSecurityAlertWebhook,
    SecurityAlertConfigError,
} from "../../../utils/security-store";

export default defineAdminApiHandler(
    async ({ env, owner }): Promise<AdminSecurityAlertConfigResponse> => {
        try {
            return await deleteSecurityAlertWebhook(env, owner.discordId);
        } catch (err) {
            if (err instanceof SecurityAlertConfigError) {
                throw createAdminHttpError(err.status, err.code, err.message);
            }
            throw err;
        }
    },
    {
        error: "alert_config_delete_failed",
        message: "Unable to remove security webhook configuration.",
    },
);
