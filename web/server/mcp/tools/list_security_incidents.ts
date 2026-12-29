import { defineMcpTool } from "vite-hub/mcp";
import { z } from "zod";

import { UNTRUSTED_SECURITY_TELEMETRY_NOTICE } from "../../../shared/utils/prompt-injection";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { querySecuritySnapshot } from "../../utils/security-store";

export default defineMcpTool({
    title: "List Security Incidents",
    description:
        "List detected voicett security incidents, recent audit events, assignable bot owners, and known owner/OAuth origins for incident triage.",
    input: z.object({
        status: z
            .enum(["open", "closed", "resolved", "dismissed", "all"])
            .default("open")
            .describe("Filter incidents by status ('closed' returns resolved + dismissed)."),
        limit: z
            .number()
            .int()
            .min(1)
            .max(100)
            .default(30)
            .describe("Maximum number of incidents to return."),
        include_events: z.boolean().default(true).describe("Include recent security audit events."),
        event_limit: z
            .number()
            .int()
            .min(1)
            .max(100)
            .default(25)
            .describe("Maximum number of recent audit events to include."),
    }),
    annotations: {
        readOnlyHint: true,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler({ status, limit, include_events, event_limit }, { event }) {
        const env = getRuntimeEnv(event);
        const snap = await querySecuritySnapshot(env, {
            status,
            incidentLimit: limit,
            includeEvents: include_events,
            eventLimit: event_limit,
        });
        return {
            untrusted_telemetry_notice: UNTRUSTED_SECURITY_TELEMETRY_NOTICE,
            timestamp: snap.timestamp,
            status_filter: snap.status_filter,
            counts: snap.counts,
            events_24h: snap.events_24h,
            monitor: snap.monitor,
            incidents: snap.incidents,
            assignable_owners: snap.assignable_owners ?? [],
            recent_events: include_events ? snap.recent_events : [],
            known_origins: snap.known_origins,
        };
    },
});
