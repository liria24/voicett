import { SECURITY_ORIGIN_KINDS } from "../../../../shared/constants/domain";
import { normalizeEnumOrNull } from "../../../../shared/utils/text";
import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
} from "../../../utils/admin-api";
import { scheduleWaitUntil } from "../../../utils/runtime-env";
import {
    deleteKnownOrigin,
    recordSecurityEvent,
    setKnownOriginTrust,
} from "../../../utils/security-store";

const MAX_LABEL_LENGTH = 120;

export default defineAdminApiHandler(
    async ({ event, env, owner }) => {
        const body = await readJsonObjectBody(event);

        const action = typeof body.action === "string" ? body.action.trim().toLowerCase() : "";
        const typedKind = normalizeEnumOrNull(body.kind, SECURITY_ORIGIN_KINDS);
        const value = typeof body.value === "string" ? body.value.trim() : "";
        const label = typeof body.label === "string" ? body.label.trim() : undefined;

        if (!typedKind || value.length === 0 || value.length > 160) {
            throw createAdminHttpError(400, "invalid_origin", "Invalid origin kind or value.");
        }
        if (label !== undefined && label.length > MAX_LABEL_LENGTH) {
            throw createAdminHttpError(
                400,
                "invalid_label",
                `Label must be at most ${MAX_LABEL_LENGTH} characters.`,
            );
        }

        if (action === "delete") {
            const deleted = await deleteKnownOrigin(env, typedKind, value);
            scheduleWaitUntil(
                event,
                recordSecurityEvent(env, {
                    source: "admin_api",
                    eventType: "origin_deleted",
                    severity: "info",
                    actorId: owner.discordId,
                    summary: `Removed known origin ${typedKind}=${value}`,
                }),
            );
            return { ok: true, deleted };
        }

        if (action === "trust" || action === "untrust") {
            const trusted = action === "trust";
            await setKnownOriginTrust(env, typedKind, value, trusted, label);
            scheduleWaitUntil(
                event,
                recordSecurityEvent(env, {
                    source: "admin_api",
                    eventType: trusted ? "origin_trusted" : "origin_untrusted",
                    severity: "info",
                    actorId: owner.discordId,
                    summary: `Marked known origin ${typedKind}=${value} as ${trusted ? "trusted" : "untrusted"}`,
                }),
            );
            return { ok: true, trusted };
        }

        throw createAdminHttpError(
            400,
            "invalid_action",
            "Action must be trust, untrust, or delete.",
        );
    },
    {
        error: "origin_update_failed",
        message: "Unable to update known origin.",
    },
);
