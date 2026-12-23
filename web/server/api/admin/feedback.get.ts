import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchVoicettFeedback, normalizeFeedbackFilter } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh, query }) => {
        const status = normalizeFeedbackFilter(query.get("status") ?? "open");
        const rawLimit = Number(query.get("limit") ?? "100");
        const limit =
            Number.isFinite(rawLimit) && rawLimit > 0 ? Math.min(200, Math.trunc(rawLimit)) : 100;
        return fetchVoicettFeedback(env, status, limit, { refresh });
    },
    {
        error: "feedback_unavailable",
        message: "Unable to load feedback items.",
    },
);
