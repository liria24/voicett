import { defineAdminApiHandler } from "../../../server/admin-api";
import { isRecord } from "../../../server/env";
import {
    VoicettApiError,
    fetchVoicettFeedback,
    normalizeFeedbackFilter,
    updateVoicettFeedbackStatus,
} from "../../../server/voicett-client";

export const GET = defineAdminApiHandler(
    async ({ c, env, refresh }) => {
        const status = normalizeFeedbackFilter(c.req.query("status") ?? "open");
        const rawLimit = Number(c.req.query("limit") ?? "100");
        const limit =
            Number.isFinite(rawLimit) && rawLimit > 0 ? Math.min(200, Math.trunc(rawLimit)) : 100;
        const data = await fetchVoicettFeedback(env, status, limit, { refresh });
        return c.json(data);
    },
    {
        error: "feedback_unavailable",
        message: "Unable to load feedback items.",
    },
);

export const PATCH = defineAdminApiHandler(
    async ({ c, env }) => {
        let body: unknown;
        try {
            body = await c.req.json();
        } catch {
            return c.json(
                { error: "invalid_json", message: "Request body must be valid JSON." },
                400,
            );
        }
        if (!isRecord(body)) {
            return c.json({ error: "invalid_body", message: "Expected JSON object." }, 400);
        }

        const id = typeof body.id === "number" ? Math.trunc(body.id) : Number(body.id);
        const status = typeof body.status === "string" ? body.status.trim().toLowerCase() : "";
        if (!Number.isSafeInteger(id) || id <= 0) {
            return c.json(
                { error: "invalid_id", message: "Feedback id must be a positive integer." },
                400,
            );
        }
        if (status !== "open" && status !== "resolved") {
            return c.json(
                { error: "invalid_status", message: "Status must be open or resolved." },
                400,
            );
        }

        try {
            const data = await updateVoicettFeedbackStatus(env, id, status);
            return c.json(data);
        } catch (err) {
            if (err instanceof VoicettApiError && (err.status === 400 || err.status === 404)) {
                return c.json({ error: err.code, message: err.message }, err.status);
            }
            throw err;
        }
    },
    {
        error: "feedback_update_failed",
        message: "Unable to update feedback status.",
    },
);
