import { HTTPError } from "vite-hub/server";
import { defineAdminApiHandler } from "../../utils/admin-api";
import { isRecord } from "../../utils/env";
import { VoicettApiError, updateVoicettFeedbackStatus } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env }) => {
        let body: unknown;
        try {
            body = await event.req.json();
        } catch {
            throw new HTTPError({
                status: 400,
                message: "Request body must be valid JSON.",
                data: {
                    error: "invalid_json",
                    message: "Request body must be valid JSON.",
                },
            });
        }
        if (!isRecord(body)) {
            throw new HTTPError({
                status: 400,
                message: "Expected JSON object.",
                data: {
                    error: "invalid_body",
                    message: "Expected JSON object.",
                },
            });
        }

        const id = typeof body.id === "number" ? Math.trunc(body.id) : Number(body.id);
        const status = typeof body.status === "string" ? body.status.trim().toLowerCase() : "";
        if (!Number.isSafeInteger(id) || id <= 0) {
            throw new HTTPError({
                status: 400,
                message: "Feedback id must be a positive integer.",
                data: {
                    error: "invalid_id",
                    message: "Feedback id must be a positive integer.",
                },
            });
        }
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
