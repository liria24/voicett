import { defineAdminApiHandler } from "../../utils/admin-api";
import { listEnrichedFeedback } from "../../utils/feedback-issues";
import { normalizeFeedbackFilter } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh, query }) => {
        const status = normalizeFeedbackFilter(query.get("status") ?? "open");
        const rawLimit = Number(query.get("limit") ?? "100");
        const limit =
            Number.isFinite(rawLimit) && rawLimit > 0 ? Math.min(200, Math.trunc(rawLimit)) : 100;
        const { flagged_count: _flagged, ...payload } = await listEnrichedFeedback(
            env,
            status,
            limit,
            { refresh },
        );
        return payload;
    },
    {
        error: "feedback_unavailable",
        message: "Unable to load feedback items.",
    },
);
