import { defineAdminApiHandler } from "../../../server/admin-api";
import { fetchVoicettGuilds, normalizeTimeRange } from "../../../server/voicett-client";

export const GET = defineAdminApiHandler(
    async ({ c, env, refresh }) => {
        const range = normalizeTimeRange(c.req.query("range"));
        const limitRaw = c.req.query("limit");
        const parsedLimit = limitRaw ? Number.parseInt(limitRaw, 10) : 50;
        const limit = Number.isFinite(parsedLimit) && parsedLimit > 0 ? parsedLimit : 50;
        const data = await fetchVoicettGuilds(env, range, limit, { refresh });
        return c.json(data);
    },
    {
        error: "guilds_unavailable",
        message: "Unable to load guild usage stats.",
    },
);
