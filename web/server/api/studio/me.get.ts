import type { StudioMeResponse } from "../../../shared/types/studio";
import { createAdminHttpError } from "../../utils/admin-api";
import { resolveAppDatabase } from "../../utils/d1";
import {
    defineStudioApiHandler,
    listConnectedStreamAccounts,
    studioProvidersEnabled,
} from "../../utils/studio-api";

export default defineStudioApiHandler<StudioMeResponse>(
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
            providers_enabled: studioProvidersEnabled(env),
        };
    },
    {
        error: "studio_me_failed",
        message: "Unable to load studio profile.",
    },
);
