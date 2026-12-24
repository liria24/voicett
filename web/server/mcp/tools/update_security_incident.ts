import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";
import { getRuntimeEnv } from "../../utils/runtime-env";
import {
    SecurityIncidentConflictError,
    updateSecurityIncidentStatus,
} from "../../utils/security-store";

export default defineMcpTool({
    title: "Update Security Incident",
    description:
        "Update the triage status (open, acknowledged, resolved, false_positive) and optional resolution note for a security incident by numeric ID.",
    input: z.object({
        id: z
            .number()
            .int()
            .positive()
            .describe("Numeric security incident ID from list_security_incidents."),
        status: z
            .enum(["open", "acknowledged", "resolved", "false_positive"])
            .describe("New incident status."),
        resolution_note: z
            .string()
            .trim()
            .max(500)
            .optional()
            .describe("Optional short triage or resolution note."),
    }),
    annotations: {
        readOnlyHint: false,
        destructiveHint: false,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler({ id, status, resolution_note }, { event, caller }) {
        const env = getRuntimeEnv(event);
        const actor = caller?.clientName
            ? `mcp:${caller.clientName}:${caller.discordId}`
            : `mcp:${caller?.discordId ?? "owner"}`;
        let result;
        try {
            result = await updateSecurityIncidentStatus(
                env,
                id,
                status,
                actor,
                resolution_note,
            );
        } catch (cause) {
            if (cause instanceof SecurityIncidentConflictError) {
                throw new McpToolError(cause.message, { cause });
            }
            throw cause;
        }
        const { incident, counts } = result;
        if (!incident) {
            throw new McpToolError(`Security incident #${id} was not found.`);
        }
        return {
            timestamp: new Date().toISOString().replace(/\.\d{3}Z$/, "Z"),
            incident,
            counts,
        };
    },
});
