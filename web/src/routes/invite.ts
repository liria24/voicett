import { defineHandler } from "void";
import { type EnvRecord, readDiscordClientId } from "../server/env";
import {
    buildDiscordInviteUrl,
    buildInviteRedirectUri,
    buildInviteStateCookie,
    createSignedInviteState,
} from "../server/invite-oauth";

export const GET = defineHandler(async (c) => {
    const env = c.env as unknown as EnvRecord;
    const clientId = readDiscordClientId(env);
    if (!clientId) {
        return c.text("Invite is currently unavailable. Please try again later.", 503);
    }

    const reqUrl = new URL(c.req.url);
    const isSecure = reqUrl.protocol === "https:";
    const state = await createSignedInviteState(env);
    const redirectUri = buildInviteRedirectUri(c.req.url, env);
    const inviteUrl = buildDiscordInviteUrl({
        clientId,
        redirectUri,
        state,
    });

    const headers = new Headers();
    headers.set("Location", inviteUrl);
    headers.set("Set-Cookie", buildInviteStateCookie(state, isSecure));
    headers.set("Cache-Control", "no-store");
    headers.set("Referrer-Policy", "no-referrer");
    return new Response(null, { status: 302, headers });
});
