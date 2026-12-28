import { createAdminHttpError, defineAdminApiHandler } from "../../utils/admin-api";
import { resolveAppDatabase } from "../../utils/d1";
import { queryCachedAdminUptimeSnapshot } from "../../utils/uptime-monitor";
import { normalizeUptimeWindow } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, query, refresh }) => {
        const db = resolveAppDatabase(env);
        if (!db) {
            throw createAdminHttpError(
                503,
                "uptime_unavailable",
                "Uptime monitor database is not configured.",
            );
        }
        const window = normalizeUptimeWindow(query.get("window") ?? undefined);
        return queryCachedAdminUptimeSnapshot(db, window, { refresh });
    },
    {
        error: "uptime_unavailable",
        message: "Unable to load uptime history.",
    },
);
