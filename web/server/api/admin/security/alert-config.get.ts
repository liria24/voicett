import type { AdminSecurityAlertConfigResponse } from "../../../../shared/types/security";
import { defineAdminApiHandler } from "../../../utils/admin-api";
import { querySecurityAlertConfigResponse } from "../../../utils/security-store";

export default defineAdminApiHandler(
    async ({ env }): Promise<AdminSecurityAlertConfigResponse> => {
        return querySecurityAlertConfigResponse(env);
    },
    {
        error: "alert_config_unavailable",
        message: "Unable to load security alert configuration.",
    },
);
