import {
    type EnvRecord,
    isRecord,
    readDiscordClientId,
    readDiscordClientSecret,
    readEnvString,
} from "./env";
import { resolvePublicOrigin } from "./origin";
import type { FetchLike } from "./voicett-client";

export const INVITE_STATE_COOKIE_NAME = "voicett_invite_state";
const INVITE_STATE_TTL_SECONDS = 600;
const DISCORD_TOKEN_TIMEOUT_MS = 6000;
const inviteHmacKeyCache = new Map<string, CryptoKey>();
// Minimal permissions required for voicett slash commands & voice playback:
// View Channels (1024) + Send Messages (2048) + Connect (1048576) + Speak (2097152) = 3148800
export const VOICETT_BOT_PERMISSIONS = "3148800";

function toBase64Url(bytes: Uint8Array): string {
    let bin = "";
    for (const b of bytes) {
        bin += String.fromCharCode(b);
    }
    return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function fromBase64Url(encoded: string): Uint8Array | null {
    try {
        const padded = encoded
            .replace(/-/g, "+")
            .replace(/_/g, "/")
            .padEnd(Math.ceil(encoded.length / 4) * 4, "=");
        const bin = atob(padded);
        const out = new Uint8Array(bin.length);
        for (let i = 0; i < bin.length; i++) {
            out[i] = bin.charCodeAt(i);
        }
        return out;
    } catch {
        return null;
    }
}

function constantTimeEqual(a: Uint8Array, b: Uint8Array): boolean {
    if (a.length !== b.length) {
        return false;
    }
    let diff = 0;
    for (let i = 0; i < a.length; i++) {
        diff |= (a[i] ?? 0) ^ (b[i] ?? 0);
    }
    return diff === 0;
}

async function importHmacKey(secret: string): Promise<CryptoKey> {
    const existing = inviteHmacKeyCache.get(secret);
    if (existing) {
        return existing;
    }
    const key = await crypto.subtle.importKey(
        "raw",
        new TextEncoder().encode(secret),
        { name: "HMAC", hash: "SHA-256" },
        false,
        ["sign", "verify"],
    );
    inviteHmacKeyCache.set(secret, key);
    return key;
}

function resolveStateSecret(env: EnvRecord): string {
    const secret =
        readEnvString(env, "OAUTH_STATE_SECRET") ??
        readEnvString(env, "BETTER_AUTH_SECRET") ??
        readEnvString(env, "VITEHUB_SECRET") ??
        readDiscordClientSecret(env);
    if (!secret) {
        throw new Error(
            "Missing state signing secret (BETTER_AUTH_SECRET or AUTH_DISCORD_CLIENT_SECRET)",
        );
    }
    return secret;
}

/**
 * Generates an HMAC-SHA256 signed, expiring state token (`<nonce>.<expUnix>.<sig>`).
 */
export async function createSignedInviteState(
    env: EnvRecord,
    nowSec = Math.floor(Date.now() / 1000),
): Promise<string> {
    const nonceBytes = new Uint8Array(18);
    crypto.getRandomValues(nonceBytes);
    const nonce = toBase64Url(nonceBytes);
    const exp = nowSec + INVITE_STATE_TTL_SECONDS;
    const payload = `${nonce}.${exp}`;
    const key = await importHmacKey(resolveStateSecret(env));
    const sigBuf = await crypto.subtle.sign("HMAC", key, new TextEncoder().encode(payload));
    const sig = toBase64Url(new Uint8Array(sigBuf));
    return `${payload}.${sig}`;
}

export async function verifySignedInviteState(
    env: EnvRecord,
    queryState: string | undefined,
    cookieState: string | undefined,
    nowSec = Math.floor(Date.now() / 1000),
): Promise<boolean> {
    if (!queryState || !cookieState) {
        return false;
    }
    const qBytes = new TextEncoder().encode(queryState);
    const cBytes = new TextEncoder().encode(cookieState);
    if (!constantTimeEqual(qBytes, cBytes)) {
        return false;
    }
    const parts = queryState.split(".");
    if (parts.length !== 3) {
        return false;
    }
    const [nonce, expStr, sigStr] = parts;
    if (!nonce || !expStr || !sigStr) {
        return false;
    }
    const exp = Number.parseInt(expStr, 10);
    if (!Number.isFinite(exp) || exp < nowSec) {
        return false;
    }
    const sigBytes = fromBase64Url(sigStr);
    if (!sigBytes) {
        return false;
    }
    const key = await importHmacKey(resolveStateSecret(env));
    const expectedBuf = await crypto.subtle.sign(
        "HMAC",
        key,
        new TextEncoder().encode(`${nonce}.${expStr}`),
    );
    return constantTimeEqual(sigBytes, new Uint8Array(expectedBuf));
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

    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), DISCORD_TOKEN_TIMEOUT_MS);
    let res: Response;
    try {
        res = await fetchImpl("https://discord.com/api/v10/oauth2/token", {
            method: "POST",
            headers: {
                "Content-Type": "application/x-www-form-urlencoded",
                Accept: "application/json",
            },
            body: body.toString(),
            signal: controller.signal,
        });
    } catch {
        return null;
    } finally {
        clearTimeout(timer);
    }
    if (!res.ok) {
        await res.body?.cancel().catch(() => undefined);
        return null;
    }
    let payload: unknown;
    try {
        payload = await res.json();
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
