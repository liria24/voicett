import { defineHandler, defineHead } from "void";
import type { EnvRecord } from "../../server/env";
import {
    INVITE_STATE_COOKIE_NAME,
    buildClearInviteStateCookie,
    buildInviteRedirectUri,
    exchangeDiscordInviteCode,
    parseCookieValue,
    verifySignedInviteState,
} from "../../server/invite-oauth";
import type { InviteCallbackProps } from "../../types/dashboard";

export const head = defineHead<InviteCallbackProps>((_c, props) => {
    const prefix =
        props.status === "success"
            ? "Added"
            : props.status === "cancelled"
              ? "Cancelled"
              : "Invite error";
    return {
        title: `${prefix} - voicett`,
    };
});

export const loader = defineHandler(async (c): Promise<InviteCallbackProps> => {
    const env = c.env as unknown as EnvRecord;
    const reqUrl = new URL(c.req.url);
    const isSecure = reqUrl.protocol === "https:";

    c.header("Set-Cookie", buildClearInviteStateCookie(isSecure));
    c.header("Cache-Control", "no-store");
    c.header("Referrer-Policy", "no-referrer");

    const errorParam = (c.req.query("error") ?? "").trim();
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

    const queryState = c.req.query("state");
    const cookieState = parseCookieValue(c.req.header("cookie"), INVITE_STATE_COOKIE_NAME);
    const stateValid = await verifySignedInviteState(env, queryState, cookieState);
    if (!stateValid) {
        return {
            status: "error",
            heading: "Session expired",
            message: "Open the invite link again to continue.",
        };
    }

    const code = (c.req.query("code") ?? "").trim();
    const fallbackGuildId = (c.req.query("guild_id") ?? "").trim();
    const validSnowflake = /^\d{17,22}$/.test(fallbackGuildId) ? fallbackGuildId : "";

    if (!code) {
        return {
            status: "error",
            heading: "Missing authorization code",
            message: "Discord returned an incomplete response. Try again.",
        };
    }

    const redirectUri = buildInviteRedirectUri(c.req.url, env);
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
        discordServerUrl: guildId ? `https://discord.com/channels/${guildId}` : "https://discord.com/app",
    };
});
