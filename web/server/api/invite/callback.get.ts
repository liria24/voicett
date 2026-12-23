import { defineHandler } from "vite-hub/server";
import type { InviteCallbackProps } from "../../../shared/types/dashboard";
import {
    INVITE_STATE_COOKIE_NAME,
    buildClearInviteStateCookie,
    buildInviteRedirectUri,
    exchangeDiscordInviteCode,
    parseCookieValue,
    verifySignedInviteState,
} from "../../utils/invite-oauth";
import { getRuntimeEnv } from "../../utils/runtime-env";

export default defineHandler(async (event): Promise<InviteCallbackProps> => {
    const env = getRuntimeEnv(event);
    const reqUrl = new URL(event.req.url);
    const isSecure = reqUrl.protocol === "https:";
    const query = reqUrl.searchParams;

    event.res.headers.append("Set-Cookie", buildClearInviteStateCookie(isSecure));
    event.res.headers.set("Cache-Control", "no-store");
    event.res.headers.set("Referrer-Policy", "no-referrer");

    const errorParam = (query.get("error") ?? "").trim();
    if (errorParam === "access_denied") {
        return {
            status: "cancelled",
            heading: "Invite cancelled",
            message: "No changes were made.",
        };
    }
    if (errorParam.length > 0) {
        return {
            status: "error",
            heading: "Unable to add bot",
            message: "Authorization did not complete. Try again.",
        };
    }

    const queryState = query.get("state") ?? undefined;
    const cookieHeader = event.req.headers.get("cookie") ?? undefined;
    const cookieState = parseCookieValue(cookieHeader, INVITE_STATE_COOKIE_NAME);
    const stateValid = await verifySignedInviteState(env, queryState, cookieState);
    if (!stateValid) {
        return {
            status: "error",
            heading: "Session expired",
            message: "Open the invite link again to continue.",
        };
    }

    const code = (query.get("code") ?? "").trim();
    const fallbackGuildId = (query.get("guild_id") ?? "").trim();
    const validSnowflake = /^\d{17,22}$/.test(fallbackGuildId) ? fallbackGuildId : "";

    if (!code) {
        return {
            status: "error",
            heading: "Missing authorization code",
            message: "Discord returned an incomplete response. Try again.",
        };
    }

    const redirectUri = buildInviteRedirectUri(event.req.url, env);
    const exchanged = await exchangeDiscordInviteCode(env, code, redirectUri);
    const guildId = exchanged?.id || validSnowflake || undefined;
    const guildName = exchanged?.name;

    return {
        status: "success",
        heading: guildName ? `Added to ${guildName}` : "Added to server",
        message: "Join a voice channel and run /join to start.",
        guildName,
        guildId,
        guildIconUrl: exchanged?.iconUrl,
        discordServerUrl: guildId
            ? `https://discord.com/channels/${guildId}`
            : "https://discord.com/app",
    };
});
