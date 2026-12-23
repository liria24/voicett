import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";
import { getRuntimeEnv, scheduleWaitUntil } from "../../utils/runtime-env";
import { fetchSourceControlSnapshot } from "../../utils/source-control-client";

export default defineMcpTool({
    title: "Get Source Control Snapshot",
    description:
        "Fetch GitHub repository pull requests (including CI checks and dependency PRs), issues, GitHub Security Alerts (Dependabot, Code Scanning, Secret Scanning, Advisories), and recent CI workflow runs via forges.",
    input: z.object({
        state: z
            .enum(["open", "closed"])
            .default("open")
            .describe("Filter pull requests and issues by open or closed state."),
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
    async handler({ state, refresh }, { event }) {
        const env = getRuntimeEnv(event);
        const cacheOrigin = event ? new URL(event.req.url).origin : undefined;
        return fetchSourceControlSnapshot(env, {
            state,
            refresh,
            cacheOrigin,
            waitUntil: (promise) => scheduleWaitUntil(event, promise),
        });
    },
});
