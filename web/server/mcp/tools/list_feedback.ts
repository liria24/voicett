import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";
import {
    listFeedbackIssueLinks,
    listRecentFeedbackIssueLinks,
} from "../../utils/feedback-issues";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { resolveSourceControlConfig } from "../../utils/source-control-client";
import { fetchVoicettFeedback, VoicettApiError } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "List User Feedback",
    description:
        "List Discord /feedback submissions (bug reports, feature requests, other) with open/resolved/total counts and linked GitHub issues.",
    input: z.object({
        status: z
            .enum(["open", "resolved", "all"])
            .default("open")
            .describe("Filter feedback items by status."),
        limit: z
            .number()
            .int()
            .min(1)
            .max(200)
            .default(50)
            .describe("Maximum number of feedback items to return."),
        refresh: z
            .boolean()
            .default(false)
            .describe("Bypass the 10-second edge read cache and query the bot directly."),
    }),
    annotations: {
        readOnlyHint: true,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler({ status, limit, refresh }, { event }) {
        const env = getRuntimeEnv(event);
        try {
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
        } catch (cause) {
            if (cause instanceof VoicettApiError) {
                throw new McpToolError("Unable to load feedback items from the voicett bot.", {
                    cause,
                });
            }
            throw cause;
        }
    },
});
