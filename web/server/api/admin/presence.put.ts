import { HTTPError } from "vite-hub/server";

import { defineAdminApiHandler, readJsonObjectBody } from "../../utils/admin-api";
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
            throw new HTTPError({
                status: 400,
                message: "Status message matched a sensitive secret or exfiltration pattern.",
                data: {
                    error: "dlp_blocked",
                    message: "Status message matched a sensitive secret or exfiltration pattern.",
                },
            });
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
