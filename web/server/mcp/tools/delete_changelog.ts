import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";

import { withMcpVoicettError } from "../../utils/mcp-errors";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { deleteVoicettChangelog } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Delete Changelog Entry",
    description:
        "Permanently delete a draft or archived changelog entry by numeric ID. Published entries must be archived first via set_changelog_status.",
    input: z.object({
        id: z.number().int().positive().describe("Numeric changelog ID from list_changelog."),
    }),
    annotations: {
        readOnlyHint: false,
        destructiveHint: true,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler({ id }, { event }) {
        const env = getRuntimeEnv(event);
        return withMcpVoicettError(
            // Published entries cannot be deleted (Go returns 400), so public /changelog caches are unaffected.
            () => deleteVoicettChangelog(env, id),
            "Unable to delete changelog entry right now.",
            {
                404: `Changelog entry #${id} was not found.`,
                400: "Cannot delete a published changelog entry. Archive it first with set_changelog_status.",
            },
        );
    },
});
