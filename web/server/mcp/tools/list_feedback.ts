import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import { UNTRUSTED_USER_CONTENT_NOTICE } from "../../../shared/utils/prompt-injection";
import { listEnrichedFeedback } from "../../utils/feedback-issues";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { VoicettApiError } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "List User Feedback",
    description:
        "List Discord /feedback submissions (bug reports, feature requests, other) with open/resolved/total counts, linked GitHub issues, and indirect prompt injection risk flags.",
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
            const { flagged_count, ...payload } = await listEnrichedFeedback(env, status, limit, {
                refresh,
            });
            return {
                untrusted_user_content_notice: UNTRUSTED_USER_CONTENT_NOTICE,
                prompt_injection_flagged_count: flagged_count,
                ...payload,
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
