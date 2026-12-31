import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";

import { UNTRUSTED_USER_CONTENT_NOTICE } from "../../../shared/utils/prompt-injection";
import { listEnrichedFeedback } from "../../utils/feedback-issues";
import { withMcpVoicettError } from "../../utils/mcp-errors";
import { getRuntimeEnv } from "../../utils/runtime-env";

export default defineMcpTool({
    title: "List User Feedback",
    description:
        "List Discord /feedback submissions (bug reports, feature requests, other) with pseudonymized guild_key/user_key identifiers, open/resolved/total counts, linked GitHub issues, and indirect prompt injection risk flags.",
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
        return withMcpVoicettError(async () => {
            const { flagged_count, ...payload } = await listEnrichedFeedback(env, status, limit, {
                refresh,
            });
            return {
                untrusted_user_content_notice: UNTRUSTED_USER_CONTENT_NOTICE,
                prompt_injection_flagged_count: flagged_count,
                ...payload,
            };
        }, "Unable to load feedback items from the voicett bot.");
    },
});
