import type { LiveMeResponse } from "../../../shared/types/live";
import { createAdminHttpError } from "../../utils/admin-api";
import { resolveAppDatabase } from "../../utils/d1";
import {
    defineLiveApiHandler,
    listConnectedStreamAccounts,
    liveProvidersEnabled,
} from "../../utils/live-api";

export default defineLiveApiHandler<LiveMeResponse>(
    async ({ env, user }) => {
        const db = resolveAppDatabase(env);
        if (!db) {
            throw createAdminHttpError(
                503,
                "database_unavailable",
                "Database binding unavailable.",
            );
        }
        const connectedAccounts = await listConnectedStreamAccounts(db, user.id);
        return {
            user,
            connected_accounts: connectedAccounts,
            providers_enabled: liveProvidersEnabled(env),
        };
    },
    {
        error: "live_me_failed",
        message: "Unable to load live profile.",
    },
);
