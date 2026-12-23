import { defineAdminApiHandler } from "../../utils/admin-api";
import { listFeedbackIssueLinks } from "../../utils/feedback-issues";
import { resolveSourceControlConfig } from "../../utils/source-control-client";
import { fetchVoicettFeedback, normalizeFeedbackFilter } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh, query }) => {
        const status = normalizeFeedbackFilter(query.get("status") ?? "open");
        const rawLimit = Number(query.get("limit") ?? "100");
        const limit =
            Number.isFinite(rawLimit) && rawLimit > 0 ? Math.min(200, Math.trunc(rawLimit)) : 100;
        const response = await fetchVoicettFeedback(env, status, limit, { refresh });
        const scConfig = resolveSourceControlConfig(env);
        const links = await listFeedbackIssueLinks(
            env,
            response.items.map((item) => item.id),
        );
        return {
            ...response,
            issue_creation_enabled: scConfig.configured && !scConfig.readOnly,
            issue_repo: scConfig.repoFullName,
            items: response.items.map((item) => {
                const linked = links.get(item.id);
                return linked ? { ...item, linked_issue: linked } : item;
            }),
        };
    },
    {
        error: "feedback_unavailable",
        message: "Unable to load feedback items.",
    },
);
