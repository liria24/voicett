import { defineHandler } from "vite-hub/server";

import { readDiscordClientId } from "../utils/env";
import {
    buildDiscordInviteUrl,
    buildInviteRedirectUri,
    buildInviteStateCookie,
    createSignedInviteState,
} from "../utils/invite-oauth";
import { getRuntimeEnv } from "../utils/runtime-env";

export default defineHandler(async (event) => {
    const env = getRuntimeEnv(event);
    const clientId = readDiscordClientId(env);
    if (!clientId) {
        return new Response("Invite is currently unavailable. Please try again later.", {
            status: 503,
            headers: {
                "Content-Type": "text/plain; charset=utf-8",
                "Cache-Control": "no-store",
            },
        });
    }

    const reqUrl = new URL(event.req.url);
    const isSecure = reqUrl.protocol === "https:";
    let state: string;
    try {
        state = await createSignedInviteState(env, { event });
    } catch (err) {
        console.error("[invite] failed to seal invite OAuth state", err);
        return new Response("Invite is currently unavailable. Please try again later.", {
            status: 503,
            headers: {
                "Content-Type": "text/plain; charset=utf-8",
                "Cache-Control": "no-store",
            },
        });
    }
    const redirectUri = buildInviteRedirectUri(event.req.url, env);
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
