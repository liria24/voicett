import { getRouterParam } from "vite-hub/server";

import {
    createAdminHttpError,
    defineAdminApiHandler,
    requirePositiveSafeInt,
} from "../../../utils/admin-api";
import { recordSecurityEvent } from "../../../utils/security-store";
import { VoicettApiError, deleteVoicettBan } from "../../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env, owner, waitUntil }) => {
        const id = requirePositiveSafeInt(
            getRouterParam(event, "id"),
            "invalid_id",
            "Ban id must be a positive integer.",
        );

        try {
            const deleted = await deleteVoicettBan(env, id);
            waitUntil(
                recordSecurityEvent(env, {
                    source: "admin_api",
                    eventType: "moderation_ban_deleted",
                    severity: "info",
                    actorId: owner.discordId ?? owner.id,
                    path: `/api/admin/bans/${id}`,
                    summary: `Removed moderation ban #${id}`,
                    metadata: { ban_id: id },
                }),
            );
            return deleted;
        } catch (err) {
            if (err instanceof VoicettApiError && (err.status === 400 || err.status === 404)) {
                throw createAdminHttpError(err.status, err.code, err.message);
            }
            throw err;
        }
    },
    {
        error: "ban_delete_failed",
        message: "Unable to delete moderation ban.",
    },
);
