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
import {
    extractRequestNetworkInfo,
    securityBurstTracker,
    shouldSampleBurstIncident,
} from "../../utils/security-request";
import { scheduleSecurityIncident } from "../../utils/security-store";

const INVITE_STATE_FAIL_WINDOW_MS = 5 * 60_000;
const INVITE_STATE_FAIL_THRESHOLD = 5;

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
            code: "cancelled",
            heading: "Invite cancelled",
            message: "No changes were made.",
        };
    }
    if (errorParam.length > 0) {
        return {
            status: "error",
            code: "oauth_error",
            heading: "Unable to add bot",
            message: "Authorization did not complete. Try again.",
        };
    }

    const queryState = query.get("state") ?? undefined;
    const cookieHeader = event.req.headers.get("cookie") ?? undefined;
    const cookieState = parseCookieValue(cookieHeader, INVITE_STATE_COOKIE_NAME);
    const stateValid = await verifySignedInviteState(env, queryState, cookieState, { event });
    if (!stateValid) {
        const net = extractRequestNetworkInfo(event);
        const ipKey = net.ipAddress ?? "unknown";
        const hits = securityBurstTracker.record(
            `invite_state_fail:${ipKey}`,
            INVITE_STATE_FAIL_WINDOW_MS,
        );
        if (shouldSampleBurstIncident(hits, INVITE_STATE_FAIL_THRESHOLD)) {
            scheduleSecurityIncident(
                event,
                env,
                {
                    fingerprint: `invite:invalid_state_burst:${ipKey}`,
                    category: "unauthorized_access",
                    severity: "medium",
                    title: `Repeated invalid invite OAuth state (${ipKey})`,
                    description: `Detected ${hits} invalid or forged invite callback state attempts from ${ipKey} within 5 minutes.`,
                    evidence: {
                        ip: net.ipAddress,
                        country: net.country,
                        asn: net.asn,
                        hits_5m: hits,
                    },
                },
                {
                    source: "web_edge",
                    eventType: "invite_state_invalid_burst",
                    net,
                    summary: `Rejected ${hits} invalid invite OAuth state callbacks from ${ipKey}`,
                },
            );
        }
        return {
            status: "error",
            code: "session_expired",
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
            code: "missing_code",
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
        code: "added",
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
