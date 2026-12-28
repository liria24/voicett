import { getQuery } from "vite-hub/server";

import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchVoicettOfficialServer } from "../../utils/voicett-client";

const SNOWFLAKE_RE = /^\d{15,22}$/;

export default defineAdminApiHandler(
    async ({ event, env, owner }) => {
        const query = getQuery(event);
        const rawInspect =
            typeof query.inspect_guild_id === "string" ? query.inspect_guild_id.trim() : "";
        const inspectGuildId = SNOWFLAKE_RE.test(rawInspect) ? rawInspect : undefined;
        return await fetchVoicettOfficialServer(env, {
            userId: owner.discordId,
            inspectGuildId,
        });
    },
    {
        error: "official_server_fetch_failed",
        message: "Unable to load official Discord server settings.",
    },
);
