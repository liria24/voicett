import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";

import {
    syncPublishedChangelogToGitHubAndPersist,
    withGitHubPublishSyncResult,
} from "../../utils/changelog-publish-sync";
import { withMcpVoicettError } from "../../utils/mcp-errors";
import { refreshAndPurgePublicChangelogCaches } from "../../utils/public-changelog";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { updateVoicettChangelog } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Set Changelog Status",
    description:
        "Transition a changelog entry by numeric ID between draft, published, and archived. Publishing assigns a monotonic publish_seq on first publish, posts to the official Discord announcement channel, refreshes public /changelog & Atom caches, and creates the GitHub Release.",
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
        return withMcpVoicettError(
            async () => {
                const res = await updateVoicettChangelog(env, id, { status });
                await refreshAndPurgePublicChangelogCaches(env);
                if (res.transitioned_to_published === true) {
                    const gh = await syncPublishedChangelogToGitHubAndPersist(env, res.item);
                    return withGitHubPublishSyncResult(res, gh);
                }
                return res;
            },
            "Unable to update changelog status right now.",
            {
                404: `Changelog entry #${id} was not found.`,
                400: "Invalid changelog ID or status.",
            },
        );
    },
});
