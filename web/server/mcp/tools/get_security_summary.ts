import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";

import { UNTRUSTED_SECURITY_TELEMETRY_NOTICE } from "../../../shared/utils/prompt-injection";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { fetchOptionalBotSecurity, querySecuritySummary } from "../../utils/security-store";

export default defineMcpTool({
    title: "Get Security Summary",
    description:
        "Inspect active security incident counts by severity, 24h audit event volume, webhook/monitor health, top open incidents, and live Go bot/API security counters.",
    input: z.object({
        include_bot: z
            .boolean()
            .default(true)
            .describe("Whether to include live security counters from the Railway Go runtime."),
        refresh: z
            .boolean()
            .default(false)
            .describe(
                "Bypass the 10-second edge read cache when querying Go bot security counters.",
            ),
    }),
    annotations: {
        readOnlyHint: true,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler({ include_bot, refresh }, { event }) {
        const env = getRuntimeEnv(event);
        const [summary, botRes] = await Promise.all([
            querySecuritySummary(env),
            fetchOptionalBotSecurity(env, { includeBot: include_bot, refresh }),
        ]);
        return {
            untrusted_telemetry_notice: UNTRUSTED_SECURITY_TELEMETRY_NOTICE,
            ...summary,
            bot_security: botRes.botSecurity,
            ...(botRes.botSecurityError ? { bot_security_error: botRes.botSecurityError } : {}),
        };
    },
});
