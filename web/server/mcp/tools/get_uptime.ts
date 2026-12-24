import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import { resolveAppDatabase } from "../../utils/d1";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { queryD1UptimeSnapshot } from "../../utils/uptime-monitor";

export default defineMcpTool({
    title: "Get Bot Uptime",
    description:
        "Fetch finalized voicett availability history and downtime/degraded buckets from D1 across 72h, 30d, or 90d windows.",
    input: z.object({
        window: z
            .enum(["72h", "30d", "90d"])
            .default("72h")
            .describe("Time window for uptime buckets."),
        refresh: z
            .boolean()
            .default(false)
            .describe("Accepted for compatibility; D1 finalized records are always read directly."),
    }),
    annotations: {
        readOnlyHint: true,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler({ window }, { event }) {
        const env = getRuntimeEnv(event);
        const db = resolveAppDatabase(env);
        if (!db) {
            throw new McpToolError("Uptime monitor database is not configured.");
        }
        return queryD1UptimeSnapshot(db, window);
    },
});
