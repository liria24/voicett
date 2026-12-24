import { HTTPError } from "vite-hub/server";

import {
    defineAdminApiHandler,
    readJsonObjectBody,
    requirePositiveSafeInt,
} from "../../utils/admin-api";
import { VoicettApiError, updateVoicettFeedbackStatus } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env }) => {
        const body = await readJsonObjectBody(event);

        const id = requirePositiveSafeInt(
            body.id,
            "invalid_id",
            "Feedback id must be a positive integer.",
        );
        const status = typeof body.status === "string" ? body.status.trim().toLowerCase() : "";
        if (status !== "open" && status !== "resolved") {
            throw new HTTPError({
                status: 400,
                message: "Status must be open or resolved.",
                data: {
                    error: "invalid_status",
                    message: "Status must be open or resolved.",
                },
            });
        }

        try {
            return await updateVoicettFeedbackStatus(env, id, status);
        } catch (err) {
            if (err instanceof VoicettApiError && (err.status === 400 || err.status === 404)) {
                throw new HTTPError({
                    status: err.status,
                    message: err.message,
                    data: {
                        error: err.code,
                        message: err.message,
                    },
                });
            }
            throw err;
        }
    },
    {
        error: "feedback_update_failed",
        message: "Unable to update feedback status.",
    },
);
