import { defineHandler, HTTPError } from "vite-hub/server";

import {
    isDevLocalAuthEnabled,
    isLoopbackLocalRequest,
    isSameOriginDevRequest,
    resolveDevLocalOwnerId,
    resolveDevLocalOwnerName,
} from "../../utils/dev-local-auth";
import { isBotOwner } from "../../utils/owner";
import { getRequestContext } from "../../utils/runtime-env";
import { mintOwnerBetterAuthSessionResponse } from "../../utils/session-minter";

/**
 * Local-development-only session minter that issues a real Better Auth session cookie
 * for a configured Discord bot owner so `/admin/**`, `/api/admin/**`, and `/oauth/consent`
 * exercise the full Better Auth + `allowBotOwnerAccess` pipeline without live Discord OAuth.
 * Dead-code eliminated in production builds (`import.meta.dev` -> `false`).
 */
export default defineHandler(async (event) => {
    if (!import.meta.dev) {
        throw new HTTPError({ status: 404, message: "Not Found" });
    }

    event.res.headers.set("Cache-Control", "no-store");

    if (!isDevLocalAuthEnabled(import.meta.dev) || !isLoopbackLocalRequest(event.req)) {
        throw new HTTPError({ status: 404, message: "Not Found" });
    }

    if (!isSameOriginDevRequest(event.req)) {
        throw new HTTPError({
            status: 403,
            message: "Cross-origin requests are not allowed for local dev sign-in.",
        });
    }

    const { env, waitUntil } = getRequestContext(event);
    const ownerDiscordId = resolveDevLocalOwnerId(env);
    if (!ownerDiscordId) {
        throw new HTTPError({
            status: 400,
            message:
                "Set OWNER_USER_IDS or VOICETT_DEV_LOCAL_OWNER_ID to a valid Discord snowflake ID.",
        });
    }

    const allowed = await isBotOwner(env, ownerDiscordId, { waitUntil });
    if (!allowed) {
        throw new HTTPError({
            status: 403,
            message:
                "Local dev owner ID is not authorized by OWNER_USER_IDS or voicett /v1/admin/owners.",
        });
    }

    return mintOwnerBetterAuthSessionResponse({
        event,
        ownerDiscordId,
        displayName: resolveDevLocalOwnerName(),
        createMethod: "dev-local",
    });
});
