import { defineAdminApiHandler } from "../../utils/admin-api";
import {
    listFeedbackIssueLinks,
    listRecentFeedbackIssueLinks,
} from "../../utils/feedback-issues";
import { resolveSourceControlConfig } from "../../utils/source-control-client";
import { fetchVoicettFeedback, normalizeFeedbackFilter } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh, query }) => {
        const status = normalizeFeedbackFilter(query.get("status") ?? "open");
        const rawLimit = Number(query.get("limit") ?? "100");
        const limit =
            Number.isFinite(rawLimit) && rawLimit > 0 ? Math.min(200, Math.trunc(rawLimit)) : 100;
        const scConfig = resolveSourceControlConfig(env);
        const [response, recent] = await Promise.all([
            fetchVoicettFeedback(env, status, limit, { refresh }),
            listRecentFeedbackIssueLinks(env, 500),
        ]);
        const links = recent.links;
        if (recent.truncated) {
            const missingIds = response.items
                .map((item) => item.id)
                .filter((id) => !links.has(id));
            if (missingIds.length > 0) {
                const extra = await listFeedbackIssueLinks(env, missingIds);
                for (const [id, link] of extra) {
                    links.set(id, link);
                }
            }
        }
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
