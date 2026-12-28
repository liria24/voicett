import { defineAdminApiHandler } from "../../utils/admin-api";
import { resetVoicettOfficialServer } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, owner }) => {
        return await resetVoicettOfficialServer(env, owner.discordId);
    },
    {
        error: "official_server_reset_failed",
        message: "Unable to clear official Discord server settings.",
    },
);
