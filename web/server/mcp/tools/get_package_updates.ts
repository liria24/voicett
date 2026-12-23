import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";
import { fetchSourceControlPackagesSnapshot } from "../../utils/package-audit";
import { getRuntimeEnv, scheduleWaitUntil } from "../../utils/runtime-env";

export default defineMcpTool({
    title: "Get Package Updates and OSV Audit",
    description:
        "Inspect go.mod, package.json, and web/package.json via forges, compare direct dependencies against Go Proxy and npm latest versions, and scan dependencies for known vulnerabilities on OSV.dev.",
    input: z.object({
        outdated_only: z
            .boolean()
            .default(false)
            .describe("Only include dependencies with major, minor, or patch updates available."),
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
    async handler({ outdated_only, refresh }, { event }) {
        const env = getRuntimeEnv(event);
        const cacheOrigin = event ? new URL(event.req.url).origin : undefined;
        const snapshot = await fetchSourceControlPackagesSnapshot(env, {
            refresh,
            cacheOrigin,
            waitUntil: (promise) => scheduleWaitUntil(event, promise),
        });
        if (!outdated_only) {
            return snapshot;
        }
        return {
            ...snapshot,
            dependencies: snapshot.dependencies.filter(
                (dep) =>
                    dep.update_kind === "major" ||
                    dep.update_kind === "minor" ||
                    dep.update_kind === "patch",
            ),
        };
    },
});
