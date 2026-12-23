import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";
import { fetchRailwayCostSnapshot } from "../../utils/railway-client";
import { getRuntimeEnv, scheduleWaitUntil } from "../../utils/runtime-env";

export default defineMcpTool({
    title: "Get Railway Cost and Resources",
    description:
        "Fetch estimated monthly and current-cycle Railway spend, per-resource cost breakdown, persistent volume usage, latest deployment status, and CPU/memory time-series.",
    input: z.object({
        range: z
            .enum(["24h", "7d"])
            .default("24h")
            .describe("Time window for CPU and memory metric series."),
        include_metrics: z
            .boolean()
            .default(true)
            .describe("Include CPU and memory time-series points."),
        refresh: z
            .boolean()
            .default(false)
            .describe("Bypass the 2-minute cache and query Railway directly."),
    }),
    annotations: {
        readOnlyHint: true,
        idempotentHint: true,
        openWorldHint: true,
    },
    async handler({ range, include_metrics, refresh }, { event }) {
        const env = getRuntimeEnv(event);
        return fetchRailwayCostSnapshot(env, {
            range,
            includeMetrics: include_metrics,
            refresh,
            waitUntil: (promise) => scheduleWaitUntil(event, promise),
        });
    },
});
