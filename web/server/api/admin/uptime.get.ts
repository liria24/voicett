import { HTTPError } from "vite-hub/server";
import { defineAdminApiHandler } from "../../utils/admin-api";
import { queryD1UptimeSnapshot, readD1Database } from "../../utils/uptime-monitor";
import { normalizeUptimeWindow } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, query }) => {
        const db = readD1Database(env);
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
        return queryD1UptimeSnapshot(db, window);
    },
    {
        error: "uptime_unavailable",
        message: "Unable to load uptime history.",
    },
);
