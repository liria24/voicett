import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import { getRuntimeEnv } from "../../utils/runtime-env";
import {
    SecurityIncidentConflictError,
    SecurityIncidentValidationError,
    updateSecurityIncident,
} from "../../utils/security-store";

export default defineMcpTool({
    title: "Update Security Incident",
    description:
        "Update the triage status (open, resolved, dismissed), owner assignee_id (or null to unassign), and/or resolution note for a security incident by numeric ID.",
    input: z.object({
        id: z
            .number()
            .int()
            .positive()
            .describe("Numeric security incident ID from list_security_incidents."),
        status: z
            .enum(["open", "resolved", "dismissed"])
            .optional()
            .describe("New incident status."),
        assignee_id: z
            .string()
            .trim()
            .max(128)
            .nullable()
            .optional()
            .describe("Owner user ID from assignable_owners, or null to unassign."),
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
    async handler({ id, status, assignee_id, resolution_note }, { event, caller }) {
        if (status === undefined && assignee_id === undefined && resolution_note === undefined) {
            throw new McpToolError(
                "Provide at least one of status, assignee_id, or resolution_note.",
            );
        }
        const env = getRuntimeEnv(event);
        const actor = caller?.clientName
            ? `mcp:${caller.clientName}:${caller.discordId}`
            : `mcp:${caller?.discordId ?? "owner"}`;
        let result;
        try {
            result = await updateSecurityIncident(env, {
                id,
                ...(status !== undefined ? { status } : {}),
                ...(assignee_id !== undefined ? { assigneeId: assignee_id } : {}),
                ...(resolution_note !== undefined ? { resolutionNote: resolution_note } : {}),
                actor,
                source: "mcp",
            });
        } catch (cause) {
            if (
                cause instanceof SecurityIncidentConflictError ||
                cause instanceof SecurityIncidentValidationError
            ) {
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
