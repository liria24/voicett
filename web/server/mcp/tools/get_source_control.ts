import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";
import { getRuntimeEnv, scheduleWaitUntil } from "../../utils/runtime-env";
import {
    fetchSourceControlSnapshot,
    filterSourceControlSnapshot,
} from "../../utils/source-control-client";

export default defineMcpTool({
    title: "Get Source Control Snapshot",
    description:
        "Fetch GitHub pull requests (with CI checks and dependency PRs), issues, security alerts, and recent CI workflow runs across liria24/voicett, liry24/voicevox-go, and liry24/voicevox_core.",
    input: z.object({
        state: z
            .enum(["open", "closed"])
            .default("open")
            .describe("Filter pull requests and issues by open or closed state."),
        repo: z
            .string()
            .optional()
            .describe(
                "Optional repository slug (e.g. liria24/voicett or liry24/voicevox-go) to filter results.",
            ),
        refresh: z
            .boolean()
            .default(false)
            .describe("Bypass the 2-minute cache and query GitHub directly."),
    }),
    annotations: {
        readOnlyHint: true,
        idempotentHint: true,
        openWorldHint: true,
    },
    async handler({ state, repo, refresh }, { event }) {
        const env = getRuntimeEnv(event);
        const cacheOrigin = event ? new URL(event.req.url).origin : undefined;
        const snapshot = await fetchSourceControlSnapshot(env, {
            state,
            refresh,
            cacheOrigin,
            waitUntil: (promise) => scheduleWaitUntil(event, promise),
        });
        return filterSourceControlSnapshot(snapshot, repo);
    },
});
