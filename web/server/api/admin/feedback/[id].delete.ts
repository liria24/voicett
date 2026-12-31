import { getRouterParam } from "vite-hub/server";

import {
    createAdminHttpError,
    defineAdminApiHandler,
    requirePositiveSafeInt,
} from "../../../utils/admin-api";
import { deleteFeedbackIssueLink } from "../../../utils/feedback-issues";
import { recordSecurityEvent } from "../../../utils/security-store";
import { VoicettApiError, deleteVoicettFeedback } from "../../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env, owner, waitUntil }) => {
        const id = requirePositiveSafeInt(
            getRouterParam(event, "id"),
            "invalid_id",
            "Feedback id must be a positive integer.",
        );

        try {
            const res = await deleteVoicettFeedback(env, id);
            await deleteFeedbackIssueLink(env, id);
            waitUntil(
                recordSecurityEvent(env, {
                    source: "admin_api",
                    eventType: "feedback_deleted",
                    severity: "info",
                    actorId: owner.discordId ?? owner.id,
                    path: `/api/admin/feedback/${id}`,
                    summary: `Deleted feedback #${id}`,
                    metadata: { feedback_id: id },
                }),
            );
            return res;
        } catch (err) {
            if (err instanceof VoicettApiError && (err.status === 400 || err.status === 404)) {
                throw createAdminHttpError(err.status, err.code, err.message);
            }
            throw err;
        }
    },
    {
        error: "feedback_delete_failed",
        message: "Unable to delete feedback item.",
    },
);
