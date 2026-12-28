import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";

import { withMcpVoicettError } from "../../utils/mcp-errors";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { updateVoicettFeedbackStatus } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Update Feedback Status",
    description:
        "Mark a Discord /feedback submission as resolved or reopen it as open by numeric ID.",
    input: z.object({
        id: z.number().int().positive().describe("Numeric feedback ID from list_feedback."),
        status: z.enum(["open", "resolved"]).describe("Target status for the feedback item."),
    }),
    annotations: {
        readOnlyHint: false,
        destructiveHint: false,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler({ id, status }, { event }) {
        const env = getRuntimeEnv(event);
        return withMcpVoicettError(
            () => updateVoicettFeedbackStatus(env, id, status),
            "Unable to update feedback status right now.",
            {
                404: `Feedback #${id} was not found.`,
                400: "Invalid feedback ID or status.",
            },
        );
    },
});
