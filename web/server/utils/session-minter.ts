import { useAuth } from "vite-hub/auth/server";
import type { H3Event } from "vite-hub/server";

import { buildBetterAuthSessionSetCookieHeader, buildExpiredCookieHeader } from "./dev-local-auth";

/**
 * Upserts a synthetic owner user record in Better Auth, creates a real session, and returns a
 * JSON response carrying signed session cookies + an expired cookie-cache header.
 * Used exclusively by guarded local-dev and Cloudflare Access preview session endpoints.
 */
export async function mintOwnerBetterAuthSessionResponse(params: {
    event: H3Event;
    ownerDiscordId: string;
    displayName: string;
    createMethod: string;
    extraHeaders?: Record<string, string>;
}): Promise<Response> {
    const auth = useAuth(params.event);
    const ctx = await auth.$context;
    const email = `${params.ownerDiscordId}@users.discord.invalid`;

    const existing = await ctx.internalAdapter.findUserByEmail(email);
    let userId: string;
    if (existing) {
        userId = existing.user.id;
        const currentDiscordId: unknown = Reflect.get(existing.user, "discordId");
        if (currentDiscordId !== params.ownerDiscordId) {
            await ctx.internalAdapter.updateUser(userId, { discordId: params.ownerDiscordId });
        }
    } else {
        const created = await ctx.internalAdapter.createUser(
            {
                email,
                emailVerified: true,
                name: params.displayName,
                discordId: params.ownerDiscordId,
            },
            { method: params.createMethod },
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
        ...params.extraHeaders,
    });
    headers.append("Set-Cookie", sessionTokenCookie);
    headers.append("Set-Cookie", clearSessionDataCookie);

    return new Response(JSON.stringify({ ok: true }), {
        status: 200,
        headers,
    });
}
