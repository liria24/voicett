import { HTTPError } from "vite-hub/server";

import { defineAdminApiHandler } from "../../utils/admin-api";
import { resolveAppDatabase } from "../../utils/d1";
import { queryCachedAdminUptimeSnapshot } from "../../utils/uptime-monitor";
import { normalizeUptimeWindow } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, query, refresh }) => {
        const db = resolveAppDatabase(env);
        if (!db) {
            throw new HTTPError({
                status: 503,
                data: {
                    error: "uptime_unavailable",
                    message: "Uptime monitor database is not configured.",
                },
            });
        }
        const window = normalizeUptimeWindow(query.get("window") ?? undefined);
        return queryCachedAdminUptimeSnapshot(db, window, { refresh });
    },
    {
        error: "uptime_unavailable",
        message: "Unable to load uptime history.",
    },
);
