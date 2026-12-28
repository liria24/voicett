import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchVoicettFlags } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh }) => {
        return fetchVoicettFlags(env, { refresh });
    },
    {
        error: "flags_fetch_failed",
        message: "Unable to load feature flags.",
    },
);
