import { useAuth } from "vite-hub/auth/server";
import { defineHandler, HTTPError } from "vite-hub/server";

import {
    buildBetterAuthSessionSetCookieHeader,
    buildExpiredCookieHeader,
    isDevLocalAuthEnabled,
    isLoopbackLocalRequest,
    isSameOriginDevRequest,
    resolveDevLocalOwnerId,
    resolveDevLocalOwnerName,
} from "../../utils/dev-local-auth";
import { isBotOwner } from "../../utils/owner";
import { getRequestContext } from "../../utils/runtime-env";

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

    const auth = useAuth(event);
    const ctx = await auth.$context;
    const email = `${ownerDiscordId}@users.discord.invalid`;
    const displayName = resolveDevLocalOwnerName();

    const existing = await ctx.internalAdapter.findUserByEmail(email);
    let userId: string;
    if (existing) {
        userId = existing.user.id;
        const currentDiscordId: unknown = Reflect.get(existing.user, "discordId");
        if (currentDiscordId !== ownerDiscordId) {
            await ctx.internalAdapter.updateUser(userId, { discordId: ownerDiscordId });
        }
    } else {
        const created = await ctx.internalAdapter.createUser(
            {
                email,
                emailVerified: true,
                name: displayName,
                discordId: ownerDiscordId,
            },
            { method: "dev-local" },
        );
        userId = created.id;
    }

    const session = await ctx.internalAdapter.createSession(userId);
    const sessionTokenCookie = await buildBetterAuthSessionSetCookieHeader({
        cookieName: ctx.authCookies.sessionToken.name,
        token: session.token,
        secret: ctx.secret,
        attributes: {
            ...ctx.authCookies.sessionToken.attributes,
            maxAge: ctx.sessionConfig.expiresIn,
        },
    });
    const clearSessionDataCookie = buildExpiredCookieHeader(
        ctx.authCookies.sessionData.name,
        ctx.authCookies.sessionData.attributes,
    );

    const headers = new Headers({
        "Cache-Control": "no-store",
        "Content-Type": "application/json; charset=utf-8",
    });
    headers.append("Set-Cookie", sessionTokenCookie);
    headers.append("Set-Cookie", clearSessionDataCookie);

    return new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers,
    });
});
