import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchVoicettUptime, normalizeUptimeWindow } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh, query }) => {
        const window = normalizeUptimeWindow(query.get("window") ?? undefined);
        return fetchVoicettUptime(env, window, { refresh });
    },
    {
        error: "uptime_unavailable",
        message: "Unable to load uptime history.",
    },
);
