import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchVoicettGuilds, normalizeTimeRange } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh, query }) => {
        const range = normalizeTimeRange(query.get("range") ?? undefined);
        const limitRaw = query.get("limit");
        const parsedLimit = limitRaw ? Number.parseInt(limitRaw, 10) : 50;
        const limit = Number.isFinite(parsedLimit) && parsedLimit > 0 ? parsedLimit : 50;
        return fetchVoicettGuilds(env, range, limit, { refresh });
    },
    {
        error: "guilds_unavailable",
        message: "Unable to load guild usage stats.",
    },
);
