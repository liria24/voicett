import { HTTPError } from "vite-hub/server";
import type {
    AdminSecurityIncidentUpdateResponse,
    SecurityIncidentStatus,
} from "../../../../shared/types/security";
import {
    defineAdminApiHandler,
    parsePositiveSafeInt,
    readJsonObjectBody,
} from "../../../utils/admin-api";
import {
    SecurityIncidentConflictError,
    updateSecurityIncidentStatus,
} from "../../../utils/security-store";

const MAX_RESOLUTION_NOTE_LENGTH = 500;

const VALID_STATUSES = new Set<SecurityIncidentStatus>([
    "open",
    "acknowledged",
    "resolved",
    "false_positive",
]);

export default defineAdminApiHandler(
    async ({ event, env, owner }): Promise<AdminSecurityIncidentUpdateResponse> => {
        const body = await readJsonObjectBody(event);

        const id = parsePositiveSafeInt(body.id);
        if (id === null) {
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
        if (note !== undefined && note.length > MAX_RESOLUTION_NOTE_LENGTH) {
            throw new HTTPError({
                status: 400,
                message: `Resolution note must be at most ${MAX_RESOLUTION_NOTE_LENGTH} characters.`,
                data: {
                    error: "invalid_resolution_note",
                    message: `Resolution note must be at most ${MAX_RESOLUTION_NOTE_LENGTH} characters.`,
                },
            });
        }

        let result;
        try {
            result = await updateSecurityIncidentStatus(
                env,
                id,
                rawStatus as SecurityIncidentStatus,
                owner.discordId,
                note,
            );
        } catch (err) {
            if (err instanceof SecurityIncidentConflictError) {
                throw new HTTPError({
                    status: 409,
                    message: err.message,
                    data: {
                        error: err.code,
                        message: err.message,
                        ...(err.activeIncidentId
                            ? { active_incident_id: err.activeIncidentId }
                            : {}),
                    },
                });
            }
            throw err;
        }

        const { incident, counts } = result;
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
