import type { AdminNavBadgesResponse } from "../../../shared/types/dashboard";
import { defineAdminApiHandler } from "../../utils/admin-api";
import { loadAdminNavBadges } from "../../utils/admin-badges";

export default defineAdminApiHandler(
    async ({ env, refresh }): Promise<AdminNavBadgesResponse> => {
        return loadAdminNavBadges(env, { refresh });
    },
    {
        error: "badges_unavailable",
        message: "Unable to load sidebar badge counts.",
    },
);
