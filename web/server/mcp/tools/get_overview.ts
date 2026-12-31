import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";

import { withMcpVoicettError } from "../../utils/mcp-errors";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { fetchVoicettOverviewEnvelope } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Get Bot Overview",
    description:
        "Fetch live voicett bot health, Discord connection status, current bot_presence configuration, active voice sessions (with pseudonymized guild keys), runtime memory/VOICEVOX pool residency, 24h/7d TTS request summary, cache stats, and popular voices.",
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
        return withMcpVoicettError(
            () => fetchVoicettOverviewEnvelope(env, { refresh }),
            "Unable to reach the voicett bot API right now.",
        );
    },
});
