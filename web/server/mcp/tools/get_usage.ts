import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import { getRuntimeEnv } from "../../utils/runtime-env";
import {
    fetchVoicettDailyActivity,
    fetchVoicettGuilds,
    fetchVoicettTimeSeries,
    VoicettApiError,
} from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Get Usage Metrics",
    description:
        "Fetch TTS request/latency/memory time-series buckets, top active Discord guilds, and optional daily activity history.",
    input: z.object({
        range: z
            .enum(["24h", "7d", "30d"])
            .default("7d")
            .describe("Aggregation range for time-series and per-guild usage."),
        guild_limit: z
            .number()
            .int()
            .min(1)
            .max(100)
            .default(25)
            .describe("Maximum number of guilds to return, ordered by activity."),
        include_daily_activity: z
            .boolean()
            .default(false)
            .describe("Also include daily calendar activity counts."),
        activity_days: z
            .number()
            .int()
            .min(30)
            .max(365)
            .default(90)
            .describe("Number of days for daily activity when include_daily_activity is true."),
        refresh: z
            .boolean()
            .default(false)
            .describe("Bypass the 10-second edge read cache and query the bot directly."),
    }),
    annotations: {
        readOnlyHint: true,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler(
        { range, guild_limit, include_daily_activity, activity_days, refresh },
        { event },
    ) {
        const env = getRuntimeEnv(event);
        try {
            const [timeseries, guilds, dailyActivity] = await Promise.all([
                fetchVoicettTimeSeries(env, range, { refresh }),
                fetchVoicettGuilds(env, range, guild_limit, { refresh }),
                include_daily_activity
                    ? fetchVoicettDailyActivity(env, activity_days, { refresh })
                    : Promise.resolve(null),
            ]);
            return {
                range,
                timeseries,
                guilds,
                ...(dailyActivity ? { daily_activity: dailyActivity } : {}),
            };
        } catch (cause) {
            if (cause instanceof VoicettApiError) {
                throw new McpToolError("Unable to load usage metrics from the voicett bot.", {
                    cause,
                });
            }
            throw cause;
        }
    },
});
