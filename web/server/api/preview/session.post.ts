import { defineHandler, HTTPError } from "vite-hub/server";

import { isSameOriginDevRequest } from "../../utils/dev-local-auth";
import { isBotOwner } from "../../utils/owner";
import {
    extractCloudflareAccessJwt,
    isPreviewEnvironment,
    resolvePreviewAccessConfig,
    resolvePreviewOwnerDiscordId,
    verifyCloudflareAccessJwt,
} from "../../utils/preview-access";
import { getRequestContext } from "../../utils/runtime-env";
import { mintOwnerBetterAuthSessionResponse } from "../../utils/session-minter";

/**
 * Preview-only session minter backed by a cryptographically verified Cloudflare Access RS256 JWT.
 * Returns 404 outside `VOICETT_ENV=preview`, re-verifies the Access JWT signature/audience/issuer/
 * email allowlist, and mints a Better Auth session against the isolated preview D1 database so the
 * owner can inspect `/admin/**` on dynamic PR preview URLs without weakening Discord OAuth redirect
 * validation or sharing production credentials.
 */
export default defineHandler(async (event) => {
    const { env, waitUntil } = getRequestContext(event);
    if (!isPreviewEnvironment(env)) {
        throw new HTTPError({ status: 404, message: "Not Found" });
    }

    event.res.headers.set("Cache-Control", "private, no-store");
    event.res.headers.set("X-Robots-Tag", "noindex, nofollow, noarchive");

    if (!isSameOriginDevRequest(event.req)) {
        throw new HTTPError({
            status: 403,
            message: "Cross-origin requests are not allowed for preview sign-in.",
        });
    }

    const accessConfig = resolvePreviewAccessConfig(env);
    if (!accessConfig) {
        throw new HTTPError({
            status: 403,
            message: "Preview Cloudflare Access verification is not configured.",
        });
    }

    const jwt = extractCloudflareAccessJwt(event.req.headers);
    if (!jwt) {
        throw new HTTPError({
            status: 403,
            message: "Cloudflare Access identity assertion is required.",
        });
    }

    const verified = await verifyCloudflareAccessJwt(jwt, accessConfig);
    if (!verified.ok) {
        throw new HTTPError({
            status: 403,
            message: "Cloudflare Access identity verification failed.",
        });
    }

    const ownerDiscordId = resolvePreviewOwnerDiscordId(env);
    if (!ownerDiscordId) {
        throw new HTTPError({
            status: 503,
            message: "Preview OWNER_USER_IDS secret is not configured.",
        });
    }

    const allowed = await isBotOwner(env, ownerDiscordId, { waitUntil });
    if (!allowed) {
        throw new HTTPError({
            status: 403,
            message: "Preview owner identity is not authorized.",
        });
    }

    const localPart = verified.email.split("@")[0]?.trim() || "Preview Owner";
    return mintOwnerBetterAuthSessionResponse({
        event,
        ownerDiscordId,
        displayName: `${localPart.slice(0, 48)} (Preview)`,
        createMethod: "cf-access-preview",
        extraHeaders: {
            "Cache-Control": "private, no-store",
            "X-Robots-Tag": "noindex, nofollow, noarchive",
        },
    });
});
