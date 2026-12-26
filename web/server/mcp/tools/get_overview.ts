import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import { getRuntimeEnv } from "../../utils/runtime-env";
import { fetchVoicettOverviewEnvelope, VoicettApiError } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Get Bot Overview",
    description:
        "Fetch live voicett bot health, Discord connection status, current bot_presence configuration, active voice sessions, runtime memory/VOICEVOX pool residency, 24h/7d TTS request summary, cache stats, and popular voices.",
    input: z.object({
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
    async handler({ refresh }, { event }) {
        const env = getRuntimeEnv(event);
        try {
            return await fetchVoicettOverviewEnvelope(env, { refresh });
        } catch (cause) {
            if (cause instanceof VoicettApiError) {
                throw new McpToolError("Unable to reach the voicett bot API right now.", { cause });
            }
            throw cause;
        }
    },
});
