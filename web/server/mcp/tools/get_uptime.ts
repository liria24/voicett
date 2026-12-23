import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { fetchVoicettUptime, VoicettApiError } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Get Bot Uptime",
    description:
        "Fetch voicett availability history and downtime buckets across 72h, 30d, or 90d windows.",
    input: z.object({
        window: z
            .enum(["72h", "30d", "90d"])
            .default("72h")
            .describe("Time window for uptime buckets."),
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
    async handler({ window, refresh }, { event }) {
        const env = getRuntimeEnv(event);
        try {
            return await fetchVoicettUptime(env, window, { refresh });
        } catch (cause) {
            if (cause instanceof VoicettApiError) {
                throw new McpToolError("Unable to load uptime history from the voicett bot.", {
                    cause,
                });
            }
            throw cause;
        }
    },
});
