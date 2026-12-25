import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import { refreshAndPurgePublicChangelogCaches } from "../../utils/public-changelog";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { updateVoicettChangelog, VoicettApiError } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Set Changelog Status",
    description:
        "Transition a changelog entry by numeric ID between draft, published, and archived. Publishing assigns a monotonic publish_seq on first publish and immediately refreshes public /changelog caches.",
    input: z.object({
        id: z.number().int().positive().describe("Numeric changelog ID from list_changelog."),
        status: z.enum(["draft", "published", "archived"]).describe("Target lifecycle status."),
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
            const res = await updateVoicettChangelog(env, id, { status });
            await refreshAndPurgePublicChangelogCaches(env);
            return res;
        } catch (cause) {
            if (cause instanceof VoicettApiError) {
                if (cause.status === 404) {
                    throw new McpToolError(`Changelog entry #${id} was not found.`, { cause });
                }
                if (cause.status === 400) {
                    throw new McpToolError("Invalid changelog ID or status.", { cause });
                }
                throw new McpToolError("Unable to update changelog status right now.", { cause });
            }
            throw cause;
        }
    },
});
