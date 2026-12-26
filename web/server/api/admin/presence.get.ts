import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchVoicettPresence } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh }) => {
        return fetchVoicettPresence(env, { refresh });
    },
    {
        error: "presence_fetch_failed",
        message: "Unable to load bot presence settings.",
    },
);
