import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";
import { fetchCloudflareCostSnapshot } from "../../utils/cloudflare-client";
import { fetchRailwayCostSnapshot } from "../../utils/railway-client";
import { getRuntimeEnv, scheduleWaitUntil } from "../../utils/runtime-env";

export default defineMcpTool({
    title: "Get Core and Web Cost & Resources",
    description:
        "Fetch Core (Railway) estimated monthly and current-cycle spend, resource breakdown, persistent volume usage, deployment history, CPU/memory time-series, and Web (Cloudflare Workers + D1) usage, cost, and deployments.",
    input: z.object({
        range: z
            .enum(["1h", "6h", "24h", "3d", "7d", "30d"])
            .default("24h")
            .describe("Time window for metric series."),
        include_metrics: z
            .boolean()
            .default(true)
            .describe("Include CPU, memory, and Web request time-series points."),
        refresh: z
            .boolean()
            .default(false)
            .describe("Bypass the 2-minute cache and query upstream APIs directly."),
    }),
    annotations: {
        readOnlyHint: true,
        idempotentHint: true,
        openWorldHint: true,
    },
    async handler({ range, include_metrics, refresh }, { event }) {
        const env = getRuntimeEnv(event);
        const waitUntil = (promise: Promise<unknown>) => scheduleWaitUntil(event, promise);
        const [core, web] = await Promise.all([
            fetchRailwayCostSnapshot(env, {
                range,
                includeMetrics: include_metrics,
                refresh,
                waitUntil,
            }),
            fetchCloudflareCostSnapshot(env, {
                range,
                refresh,
                waitUntil,
            }),
        ]);
        return {
            ...core,
            web,
        };
    },
});
