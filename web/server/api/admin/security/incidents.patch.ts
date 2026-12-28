import { SECURITY_INCIDENT_STATUSES } from "../../../../shared/constants/domain";
import type { AdminSecurityIncidentUpdateResponse } from "../../../../shared/types/security";
import { normalizeEnumOrNull } from "../../../../shared/utils/text";
import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
    requirePositiveSafeInt,
} from "../../../utils/admin-api";
import {
    SecurityIncidentConflictError,
    updateSecurityIncidentStatus,
} from "../../../utils/security-store";

const MAX_RESOLUTION_NOTE_LENGTH = 500;

export default defineAdminApiHandler(
    async ({ event, env, owner }): Promise<AdminSecurityIncidentUpdateResponse> => {
        const body = await readJsonObjectBody(event);

        const id = requirePositiveSafeInt(
            body.id,
            "invalid_id",
            "Incident id must be a positive integer.",
        );

        const status = normalizeEnumOrNull(body.status, SECURITY_INCIDENT_STATUSES);
        if (!status) {
            throw createAdminHttpError(
                400,
                "invalid_status",
                "Status must be open, acknowledged, resolved, or false_positive.",
            );
        }

        const note =
            typeof body.resolution_note === "string" ? body.resolution_note.trim() : undefined;
        if (note !== undefined && note.length > MAX_RESOLUTION_NOTE_LENGTH) {
            throw createAdminHttpError(
                400,
                "invalid_resolution_note",
                `Resolution note must be at most ${MAX_RESOLUTION_NOTE_LENGTH} characters.`,
            );
        }

        let result;
        try {
            result = await updateSecurityIncidentStatus(env, id, status, owner.discordId, note);
        } catch (err) {
            if (err instanceof SecurityIncidentConflictError) {
                throw createAdminHttpError(
                    409,
                    err.code,
                    err.message,
                    err.activeIncidentId ? { active_incident_id: err.activeIncidentId } : undefined,
                );
            }
            throw err;
        }

        const { incident, counts } = result;
        if (!incident) {
            throw createAdminHttpError(404, "not_found", `Incident #${id} not found.`);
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
