import { HTTPError } from "vite-hub/server";
import type {
    AdminSecurityIncidentUpdateResponse,
    SecurityIncidentStatus,
} from "../../../../shared/types/security";
import { defineAdminApiHandler, readJsonObjectBody } from "../../../utils/admin-api";
import { updateSecurityIncidentStatus } from "../../../utils/security-store";

const VALID_STATUSES = new Set<SecurityIncidentStatus>([
    "open",
    "acknowledged",
    "resolved",
    "false_positive",
]);

export default defineAdminApiHandler(
    async ({ event, env, owner }): Promise<AdminSecurityIncidentUpdateResponse> => {
        const body = await readJsonObjectBody(event);

        const id = typeof body.id === "number" ? Math.trunc(body.id) : Number(body.id);
        if (!Number.isSafeInteger(id) || id <= 0) {
            throw new HTTPError({
                status: 400,
                message: "Incident id must be a positive integer.",
                data: { error: "invalid_id", message: "Incident id must be a positive integer." },
            });
        }

        const rawStatus = typeof body.status === "string" ? body.status.trim().toLowerCase() : "";
        if (!VALID_STATUSES.has(rawStatus as SecurityIncidentStatus)) {
            throw new HTTPError({
                status: 400,
                message: "Status must be open, acknowledged, resolved, or false_positive.",
                data: {
                    error: "invalid_status",
                    message: "Status must be open, acknowledged, resolved, or false_positive.",
                },
            });
        }

        const note =
            typeof body.resolution_note === "string" ? body.resolution_note.trim() : undefined;

        const { incident, counts } = await updateSecurityIncidentStatus(
            env,
            id,
            rawStatus as SecurityIncidentStatus,
            owner.discordId,
            note,
        );
        if (!incident) {
            throw new HTTPError({
                status: 404,
                message: `Incident #${id} not found.`,
                data: { error: "not_found", message: `Incident #${id} not found.` },
            });
        }

        return {
            timestamp: new Date().toISOString().replace(/\.\d{3}Z$/, "Z"),
            incident,
            counts,
        };
    },
    {
        error: "incident_update_failed",
        message: "Unable to update security incident.",
    },
);
