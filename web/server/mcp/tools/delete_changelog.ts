import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import { getRuntimeEnv } from "../../utils/runtime-env";
import { deleteVoicettChangelog, VoicettApiError } from "../../utils/voicett-client";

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
        try {
            // Published entries cannot be deleted (Go returns 400), so public /changelog caches are unaffected.
            return await deleteVoicettChangelog(env, id);
        } catch (cause) {
            if (cause instanceof VoicettApiError) {
                if (cause.status === 404) {
                    throw new McpToolError(`Changelog entry #${id} was not found.`, { cause });
                }
                if (cause.status === 400) {
                    throw new McpToolError(
                        "Cannot delete a published changelog entry. Archive it first with set_changelog_status.",
                        { cause },
                    );
                }
                throw new McpToolError("Unable to delete changelog entry right now.", { cause });
            }
            throw cause;
        }
    },
});
