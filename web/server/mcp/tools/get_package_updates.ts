import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";
import {
    fetchSourceControlPackagesSnapshot,
    filterPackageUpdatesSnapshot,
} from "../../utils/package-audit";
import { getRuntimeEnv, scheduleWaitUntil } from "../../utils/runtime-env";

export default defineMcpTool({
    title: "Get Package Updates and OSV Audit",
    description:
        "Inspect go.mod, package.json, web/package.json, and Cargo.toml across configured repositories, compare direct dependencies against Go Proxy, npm, and crates.io sparse index, and scan all dependencies on OSV.dev.",
    input: z.object({
        outdated_only: z
            .boolean()
            .default(false)
            .describe("Only include dependencies with major, minor, or patch updates available."),
        repo: z
            .string()
            .optional()
            .describe("Optional repository slug to filter dependencies and OSV alerts."),
        refresh: z
            .boolean()
            .default(false)
            .describe("Bypass the 6-hour cache and re-scan manifests, registries, and OSV.dev."),
    }),
    annotations: {
        readOnlyHint: true,
        idempotentHint: true,
        openWorldHint: true,
    },
    async handler({ outdated_only, repo, refresh }, { event }) {
        const env = getRuntimeEnv(event);
        const cacheOrigin = event ? new URL(event.req.url).origin : undefined;
        const snapshot = await fetchSourceControlPackagesSnapshot(env, {
            refresh,
            cacheOrigin,
            waitUntil: (promise) => scheduleWaitUntil(event, promise),
        });
        return filterPackageUpdatesSnapshot(snapshot, {
            repo,
            outdatedOnly: outdated_only,
        });
    },
});
