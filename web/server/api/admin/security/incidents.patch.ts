import { SECURITY_INCIDENT_STATUSES } from "../../../../shared/constants/domain";
import type {
    AdminSecurityIncidentUpdateResponse,
    SecurityIncidentStatus,
} from "../../../../shared/types/security";
import { normalizeEnumOrNull } from "../../../../shared/utils/text";
import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
    requirePositiveSafeInt,
} from "../../../utils/admin-api";
import {
    SecurityIncidentConflictError,
    SecurityIncidentValidationError,
    updateSecurityIncident,
} from "../../../utils/security-store";

const MAX_RESOLUTION_NOTE_LENGTH = 500;
const MAX_ASSIGNEE_ID_LENGTH = 128;

export default defineAdminApiHandler(
    async ({ event, env, owner, waitUntil }): Promise<AdminSecurityIncidentUpdateResponse> => {
        const body = await readJsonObjectBody(event);

        const id = requirePositiveSafeInt(
            body.id,
            "invalid_id",
            "Incident id must be a positive integer.",
        );

        let status: SecurityIncidentStatus | undefined;
        if (body.status !== undefined) {
            const parsedStatus = normalizeEnumOrNull(body.status, SECURITY_INCIDENT_STATUSES);
            if (!parsedStatus) {
                throw createAdminHttpError(
                    400,
                    "invalid_status",
                    "Status must be open, resolved, or dismissed.",
                );
            }
            status = parsedStatus;
        }

        let assigneeId: string | null | undefined;
        if (body.assignee_id !== undefined) {
            if (body.assignee_id === null || body.assignee_id === "") {
                assigneeId = null;
            } else if (
                typeof body.assignee_id === "string" &&
                body.assignee_id.trim().length > 0 &&
                body.assignee_id.trim().length <= MAX_ASSIGNEE_ID_LENGTH
            ) {
                assigneeId = body.assignee_id.trim();
            } else {
                throw createAdminHttpError(
                    400,
                    "invalid_assignee",
                    "Assignee id must be a valid owner user id or null.",
                );
            }
        }

        let note: string | undefined;
        if (body.resolution_note !== undefined) {
            if (typeof body.resolution_note !== "string") {
                throw createAdminHttpError(
                    400,
                    "invalid_resolution_note",
                    "Resolution note must be a string.",
                );
            }
            note = body.resolution_note.trim();
            if (note.length > MAX_RESOLUTION_NOTE_LENGTH) {
                throw createAdminHttpError(
                    400,
                    "invalid_resolution_note",
                    `Resolution note must be at most ${MAX_RESOLUTION_NOTE_LENGTH} characters.`,
                );
            }
        }

        if (status === undefined && assigneeId === undefined && note === undefined) {
            throw createAdminHttpError(
                400,
                "empty_update",
                "Provide at least one of status, assignee_id, or resolution_note.",
            );
        }

        let result;
        try {
            result = await updateSecurityIncident(env, {
                id,
                ...(status !== undefined ? { status } : {}),
                ...(assigneeId !== undefined ? { assigneeId } : {}),
                ...(note !== undefined ? { resolutionNote: note } : {}),
                actor: owner.discordId,
                waitUntil,
            });
        } catch (err) {
            if (err instanceof SecurityIncidentConflictError) {
                throw createAdminHttpError(
                    409,
                    err.code,
                    err.message,
                    err.activeIncidentId ? { active_incident_id: err.activeIncidentId } : undefined,
                );
            }
            if (err instanceof SecurityIncidentValidationError) {
                throw createAdminHttpError(err.status, err.code, err.message);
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
