import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
} from "../../utils/admin-api";
import {
    checkPresenceDlp,
    mapPresenceUpstreamError,
    parsePresenceUpdateBody,
} from "../../utils/presence-validation";
import { updateVoicettPresence } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env, owner }) => {
        const body = await readJsonObjectBody(event);
        const payload = parsePresenceUpdateBody(body);

        const dlpHits = checkPresenceDlp({
            event,
            env,
            source: "admin_api",
            actorId: owner.discordId,
            activityText: payload.activity_text,
        });
        if (dlpHits.length > 0) {
            throw createAdminHttpError(
                400,
                "dlp_blocked",
                "Status message matched a sensitive secret or exfiltration pattern.",
            );
        }

        try {
            return await updateVoicettPresence(env, payload);
        } catch (err) {
            mapPresenceUpstreamError(err);
        }
    },
    {
        error: "presence_update_failed",
        message: "Unable to update bot presence settings.",
    },
);
