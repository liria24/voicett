import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";

import { withMcpVoicettError } from "../../utils/mcp-errors";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { fetchVoicettChangelog } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "List Changelog Entries",
    description:
        "List voicett changelog / release note entries stored in the bot database, optionally filtered by status (all, draft, published, archived). Includes publish_seq, notify_on_join, and Japanese/English fields.",
    input: z.object({
        status: z
            .enum(["all", "draft", "published", "archived"])
            .default("all")
            .describe("Lifecycle status filter."),
        limit: z
            .number()
            .int()
            .min(1)
            .max(200)
            .default(50)
            .describe("Maximum number of entries to return."),
    }),
    annotations: {
        readOnlyHint: true,
        destructiveHint: false,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler({ status, limit }, { event }) {
        const env = getRuntimeEnv(event);
        return withMcpVoicettError(
            () => fetchVoicettChangelog(env, status, limit),
            "Unable to load changelog entries right now.",
        );
    },
});
