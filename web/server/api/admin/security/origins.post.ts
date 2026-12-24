import { HTTPError } from "vite-hub/server";

import type { SecurityOriginKind } from "../../../../shared/types/security";
import { defineAdminApiHandler, readJsonObjectBody } from "../../../utils/admin-api";
import { scheduleWaitUntil } from "../../../utils/runtime-env";
import {
    deleteKnownOrigin,
    recordSecurityEvent,
    setKnownOriginTrust,
} from "../../../utils/security-store";

const MAX_LABEL_LENGTH = 120;

const VALID_KINDS = new Set<SecurityOriginKind>([
    "owner_ip",
    "owner_country",
    "owner_asn",
    "owner_ua",
    "oauth_client",
]);

export default defineAdminApiHandler(
    async ({ event, env, owner }) => {
        const body = await readJsonObjectBody(event);

        const action = typeof body.action === "string" ? body.action.trim().toLowerCase() : "";
        const kind = typeof body.kind === "string" ? body.kind.trim() : "";
        const value = typeof body.value === "string" ? body.value.trim() : "";
        const label = typeof body.label === "string" ? body.label.trim() : undefined;

        if (
            !VALID_KINDS.has(kind as SecurityOriginKind) ||
            value.length === 0 ||
            value.length > 160
        ) {
            throw new HTTPError({
                status: 400,
                message: "Invalid origin kind or value.",
                data: { error: "invalid_origin", message: "Invalid origin kind or value." },
            });
        }
        if (label !== undefined && label.length > MAX_LABEL_LENGTH) {
            throw new HTTPError({
                status: 400,
                message: `Label must be at most ${MAX_LABEL_LENGTH} characters.`,
                data: {
                    error: "invalid_label",
                    message: `Label must be at most ${MAX_LABEL_LENGTH} characters.`,
                },
            });
        }

        const typedKind = kind as SecurityOriginKind;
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

        throw new HTTPError({
            status: 400,
            message: "Action must be trust, untrust, or delete.",
            data: { error: "invalid_action", message: "Action must be trust, untrust, or delete." },
        });
    },
    {
        error: "origin_update_failed",
        message: "Unable to update known origin.",
    },
);
