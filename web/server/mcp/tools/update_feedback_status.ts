import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { updateVoicettFeedbackStatus, VoicettApiError } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Update Feedback Status",
    description:
        "Mark a Discord /feedback submission as resolved or reopen it as open by numeric ID.",
    input: z.object({
        id: z
            .number()
            .int()
            .positive()
            .describe("Numeric feedback ID from list_feedback."),
        status: z
            .enum(["open", "resolved"])
            .describe("Target status for the feedback item."),
    }),
    annotations: {
        readOnlyHint: false,
        destructiveHint: false,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler({ id, status }, { event }) {
        const env = getRuntimeEnv(event);
        try {
            return await updateVoicettFeedbackStatus(env, id, status);
        } catch (cause) {
            if (cause instanceof VoicettApiError) {
                if (cause.status === 404) {
                    throw new McpToolError(`Feedback #${id} was not found.`, { cause });
                }
                if (cause.status === 400) {
                    throw new McpToolError("Invalid feedback ID or status.", { cause });
                }
                throw new McpToolError("Unable to update feedback status right now.", { cause });
            }
            throw cause;
        }
    },
});
