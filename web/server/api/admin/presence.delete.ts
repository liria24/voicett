import { defineAdminApiHandler } from "../../utils/admin-api";
import { mapPresenceUpstreamError } from "../../utils/presence-validation";
import { resetVoicettPresence } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env }) => {
        try {
            return await resetVoicettPresence(env);
        } catch (err) {
            mapPresenceUpstreamError(err);
        }
    },
    {
        error: "presence_reset_failed",
        message: "Unable to reset bot presence settings.",
    },
);
