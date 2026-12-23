import { defineAdminApiHandler } from "../../../server/admin-api";
import { fetchVoicettUptime, normalizeUptimeWindow } from "../../../server/voicett-client";

export const GET = defineAdminApiHandler(
    async ({ c, env, refresh }) => {
        const window = normalizeUptimeWindow(c.req.query("window"));
        const data = await fetchVoicettUptime(env, window, { refresh });
        return c.json(data);
    },
    {
        error: "uptime_unavailable",
        message: "Unable to load uptime history.",
    },
);
