import { SecretEnv, seal, unseal } from "vite-hub/env";
import { runWithCloudflareEnv } from "vite-hub/env/server";
import type { Duration, ViteHubContext } from "vite-hub/runtime";
import { z } from "zod";

import { isRecord, readDiscordClientId, readDiscordClientSecret } from "./env";
import type { EnvRecord } from "./env";
import { fetchJsonWithTimeout } from "./http-client";
import { resolvePublicOrigin } from "./origin";
import type { FetchLike } from "./voicett-client";

export const INVITE_STATE_COOKIE_NAME = "voicett_invite_state";
const INVITE_STATE_PURPOSE = "voicett:invite-state";
const INVITE_STATE_TTL: Duration = "10m";
const INVITE_STATE_TTL_SECONDS = 600;
const DISCORD_TOKEN_TIMEOUT_MS = 6000;
// Minimal permissions required for voicett slash commands & voice playback:
// View Channels (1024) + Send Messages (2048) + Connect (1048576) + Speak (2097152) = 3148800
export const VOICETT_BOT_PERMISSIONS = "3148800";

const inviteStatePayloadSchema = z.object({
    nonce: z.string().min(16).max(64),
});

function constantTimeEqualStrings(a: string, b: string): boolean {
    const encoder = new TextEncoder();
    const aBytes = encoder.encode(a);
    const bBytes = encoder.encode(b);
    let diff = aBytes.length ^ bBytes.length;
    const len = Math.max(aBytes.length, bBytes.length);
    for (let i = 0; i < len; i++) {
        diff |= (aBytes[i] ?? 0) ^ (bBytes[i] ?? 0);
    }
    return diff === 0;
}

function generateRandomNonceHex(byteLength = 18): string {
    const bytes = new Uint8Array(byteLength);
    crypto.getRandomValues(bytes);
    let out = "";
    for (const byte of bytes) {
        out += byte.toString(16).padStart(2, "0");
    }
    return out;
}

export interface InviteStateSealOptions {
    event?: ViteHubContext;
    ttl?: Duration;
}

export interface InviteStateUnsealOptions {
    event?: ViteHubContext;
}

function toCloudflareSealEnv(env: EnvRecord): EnvRecord {
    const secret = env.VITEHUB_SECRET;
    if (!(secret instanceof SecretEnv)) {
        return env;
    }
    return {
        ...env,
        VITEHUB_SECRET: secret.unseal(),
    };
}

/**
 * Generates an AES-GCM encrypted, authenticated, expiring invite OAuth state token via
 * ViteHub's `seal()` derived from `VITEHUB_SECRET` (with `VITEHUB_SECRET_PREVIOUS` rotation).
 */
export async function createSignedInviteState(
    env: EnvRecord,
    options?: InviteStateSealOptions,
): Promise<string> {
    const payload = { nonce: generateRandomNonceHex() };
    const ttl = options?.ttl ?? INVITE_STATE_TTL;
    if (options?.event) {
        return seal(INVITE_STATE_PURPOSE, payload, { ttl, event: options.event });
    }
    return runWithCloudflareEnv(toCloudflareSealEnv(env), () =>
        seal(INVITE_STATE_PURPOSE, payload, { ttl }),
    );
}

export async function verifySignedInviteState(
    env: EnvRecord,
    queryState: string | undefined,
    cookieState: string | undefined,
    options?: InviteStateUnsealOptions,
): Promise<boolean> {
    if (!queryState || !cookieState) {
        return false;
    }
    if (!constantTimeEqualStrings(queryState, cookieState)) {
        return false;
    }
    try {
        const [error, payload] = options?.event
            ? await unseal(INVITE_STATE_PURPOSE, queryState, {
                  event: options.event,
                  schema: inviteStatePayloadSchema,
              })
            : await runWithCloudflareEnv(toCloudflareSealEnv(env), () =>
                  unseal(INVITE_STATE_PURPOSE, queryState, {
                      schema: inviteStatePayloadSchema,
                  }),
              );
        return error === undefined && payload !== undefined;
    } catch {
        return false;
    }
}

export function buildDiscordInviteUrl(params: {
    clientId: string;
    redirectUri: string;
    state: string;
}): string {
    const url = new URL("https://discord.com/oauth2/authorize");
    url.searchParams.set("client_id", params.clientId);
    url.searchParams.set("permissions", VOICETT_BOT_PERMISSIONS);
    url.searchParams.set("response_type", "code");
    url.searchParams.set("redirect_uri", params.redirectUri);
    url.searchParams.set("scope", "bot applications.commands");
    url.searchParams.set("state", params.state);
    return url.toString();
}

export function buildInviteRedirectUri(requestUrl: string, env: EnvRecord): string {
    const origin = resolvePublicOrigin(requestUrl, env);
    return `${origin}/invite/callback`;
}

export function buildInviteStateCookie(state: string, isSecure: boolean): string {
    const attrs = [
        `${INVITE_STATE_COOKIE_NAME}=${encodeURIComponent(state)}`,
        "Path=/",
        `Max-Age=${INVITE_STATE_TTL_SECONDS}`,
        "HttpOnly",
        "SameSite=Lax",
    ];
    if (isSecure) {
        attrs.push("Secure");
    }
    return attrs.join("; ");
}

export function buildClearInviteStateCookie(isSecure: boolean): string {
    const attrs = [
        `${INVITE_STATE_COOKIE_NAME}=`,
        "Path=/",
        "Max-Age=0",
        "HttpOnly",
        "SameSite=Lax",
    ];
    if (isSecure) {
        attrs.push("Secure");
    }
    return attrs.join("; ");
}

export function parseCookieValue(
    cookieHeader: string | undefined,
    name: string,
): string | undefined {
    if (!cookieHeader) {
        return undefined;
    }
    const pairs = cookieHeader.split(";");
    for (const pair of pairs) {
        const idx = pair.indexOf("=");
        if (idx <= 0) {
            continue;
        }
        const key = pair.slice(0, idx).trim();
        if (key === name) {
            try {
                return decodeURIComponent(pair.slice(idx + 1).trim());
            } catch {
                return pair.slice(idx + 1).trim();
            }
        }
    }
    return undefined;
}

export interface ExchangedInviteGuild {
    id: string;
    name: string;
    iconUrl?: string;
}

/**
 * Exchanges the Discord Bot invite authorization code to confirm legitimacy and extract
 * the destination guild name/icon without storing any OAuth tokens.
 */
export async function exchangeDiscordInviteCode(
    env: EnvRecord,
    code: string,
    redirectUri: string,
    fetchImpl: FetchLike = fetch,
): Promise<ExchangedInviteGuild | null> {
    const clientId = readDiscordClientId(env);
    const clientSecret = readDiscordClientSecret(env);
    if (!clientId || !clientSecret) {
        return null;
    }

    const body = new URLSearchParams({
        client_id: clientId,
        client_secret: clientSecret,
        grant_type: "authorization_code",
        code,
        redirect_uri: redirectUri,
    });

    let payload: unknown;
    try {
        const res = await fetchJsonWithTimeout(
            fetchImpl,
            "https://discord.com/api/v10/oauth2/token",
            {
                method: "POST",
                headers: {
                    "Content-Type": "application/x-www-form-urlencoded",
                    Accept: "application/json",
                },
                body: body.toString(),
            },
            DISCORD_TOKEN_TIMEOUT_MS,
            { swallowJsonError: true },
        );
        if (!res.ok) {
            return null;
        }
        payload = res.data;
    } catch {
        return null;
    }
    if (!isRecord(payload) || !isRecord(payload.guild)) {
        return null;
    }
    const guild = payload.guild;
    const id = typeof guild.id === "string" ? guild.id : "";
    const name = typeof guild.name === "string" ? guild.name : "";
    if (!id) {
        return null;
    }
    const iconHash =
        typeof guild.icon === "string" && guild.icon.length > 0 ? guild.icon : undefined;
    const iconUrl = iconHash
        ? `https://cdn.discordapp.com/icons/${encodeURIComponent(id)}/${encodeURIComponent(iconHash)}.png?size=128`
        : undefined;
    return {
        id,
        name: name || `Server (${id})`,
        iconUrl,
    };
}
