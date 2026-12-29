import { readEnvString, readOidcBinding } from "./env";
import type { EnvRecord } from "./env";
import { cancelResponseBody, fetchWithTimeout } from "./http-client";
import type { FetchLike } from "./http-client";
import { audienceMatches, decodeBase64ToBytes, parseJwtSegments } from "./jwt";
import { normalizePrivateKeyPem } from "./source-control/config";
import { VoicettApiError } from "./voicett/auth";

export const DEFAULT_ADMIN_OIDC_AUDIENCE = "https://voicett-api.internal";
export const DEFAULT_STUDIO_OIDC_AUDIENCE = "https://voicett-studio.internal";
export const STUDIO_DELEGATION_ISSUER = "voicett-web-studio";
export const STUDIO_DELEGATION_TTL_SECONDS = 60;
export const DEFAULT_STUDIO_DELEGATION_KID = "studio-v1";

const STUDIO_OIDC_EXPIRY_BUFFER_MS = 60_000;
const STUDIO_OIDC_FALLBACK_TTL_MS = 60_000;
const STUDIO_REQUEST_TIMEOUT_MS = 8_000;

interface CachedStudioOidcToken {
    token: string;
    expiresAtMs: number;
}

// Workers-safe: store ONLY resolved plain strings, never in-flight Promises.
const studioOidcTokenCache = new Map<string, CachedStudioOidcToken>();

export function clearStudioAuthCacheForTest(): void {
    studioOidcTokenCache.clear();
}

function base64UrlEncodeBytes(bytes: Uint8Array): string {
    let binary = "";
    for (const byte of bytes) {
        binary += String.fromCharCode(byte);
    }
    return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

function base64UrlEncodeJson(obj: Record<string, unknown>): string {
    return base64UrlEncodeBytes(new TextEncoder().encode(JSON.stringify(obj)));
}

function generateJtiHex(): string {
    const bytes = new Uint8Array(16);
    crypto.getRandomValues(bytes);
    let hex = "";
    for (const byte of bytes) {
        hex += byte.toString(16).padStart(2, "0");
    }
    return hex;
}

function parseJwtExpiryMs(token: string): number | null {
    const parsed = parseJwtSegments(token);
    if (!parsed) {
        return null;
    }
    const exp = parsed.payload.exp;
    if (typeof exp === "number" && Number.isFinite(exp)) {
        return exp * 1000;
    }
    return null;
}

function decodePemPkcs8ToBytes(pem: string): Uint8Array<ArrayBuffer> | null {
    const normalized = normalizePrivateKeyPem(pem);
    const match = /-----BEGIN PRIVATE KEY-----([\s\S]+?)-----END PRIVATE KEY-----/.exec(normalized);
    if (!match?.[1]) {
        return null;
    }
    return decodeBase64ToBytes(match[1].replaceAll(/\s+/g, ""));
}

function decodePemSpkiToBytes(pem: string): Uint8Array<ArrayBuffer> | null {
    const normalized = normalizePrivateKeyPem(pem);
    const match = /-----BEGIN PUBLIC KEY-----([\s\S]+?)-----END PUBLIC KEY-----/.exec(normalized);
    if (!match?.[1]) {
        return null;
    }
    return decodeBase64ToBytes(match[1].replaceAll(/\s+/g, ""));
}

function normalizeAudience(aud: string): string {
    return aud.trim().replace(/\/+$/, "");
}

/**
 * Resolves the Studio OIDC audience and refuses any misconfiguration that collides with the
 * Admin OIDC audience (`https://voicett-api.internal` / `OIDC_AUDIENCE`, M-7).
 */
export function studioOidcAudience(env: EnvRecord): string {
    const aud = readEnvString(env, "STUDIO_OIDC_AUDIENCE") ?? DEFAULT_STUDIO_OIDC_AUDIENCE;
    const adminAud = readEnvString(env, "OIDC_AUDIENCE") ?? DEFAULT_ADMIN_OIDC_AUDIENCE;
    const normAud = normalizeAudience(aud);
    if (
        !normAud ||
        normAud === normalizeAudience(DEFAULT_ADMIN_OIDC_AUDIENCE) ||
        normAud === normalizeAudience(adminAud)
    ) {
        throw new VoicettApiError(
            503,
            "studio_oidc_audience_collision",
            "STUDIO_OIDC_AUDIENCE must remain distinct from the admin OIDC audience.",
        );
    }
    return aud;
}

/**
 * Strictly validates and resolves a `/v1/studio/*` endpoint URL against `baseUrl`,
 * blocking dot-segment traversal, backslashes, fragments, control chars, and encoded slashes (M-1).
 */
export function resolveStudioEndpointUrl(baseUrl: string, path: string): string {
    if (
        !path.startsWith("/v1/studio/") ||
        path.includes("..") ||
        path.includes("\\") ||
        path.includes("#") ||
        /[\s\p{Cc}]/u.test(path) ||
        /%2e|%2f|%5c/i.test(path)
    ) {
        throw new VoicettApiError(
            400,
            "invalid_studio_path",
            "Studio client may only invoke canonical /v1/studio/* endpoints.",
        );
    }
    const cleanBase = baseUrl.replace(/\/+$/, "");
    let baseOrigin: string;
    let resolved: URL;
    try {
        baseOrigin = new URL(cleanBase).origin;
        resolved = new URL(`${cleanBase}${path}`);
    } catch {
        throw new VoicettApiError(
            503,
            "voicett_url_invalid",
            "VOICETT_API_BASE_URL is not a valid URL.",
        );
    }
    if (resolved.origin !== baseOrigin || !resolved.pathname.startsWith("/v1/studio/")) {
        throw new VoicettApiError(
            400,
            "invalid_studio_path",
            "Studio client resolved outside /v1/studio/*.",
        );
    }
    return resolved.toString();
}

/**
 * Acquires a short-lived Cloudflare Workers OIDC JWT strictly from `VOICETT_STUDIO_OIDC`
 * (`aud = https://voicett-studio.internal`). Never falls back to admin `VOICETT_OIDC` (C4)
 * and never caches near-expiry tokens past their `exp` (M-7).
 */
export async function acquireVoicettStudioOidcToken(
    env: EnvRecord,
    options?: { forceRefresh?: boolean; nowMs?: number },
): Promise<string> {
    const nowMs = options?.nowMs ?? Date.now();
    const binding = readOidcBinding(env, "VOICETT_STUDIO_OIDC");
    if (!binding) {
        throw new VoicettApiError(
            503,
            "studio_oidc_unavailable",
            "VOICETT_STUDIO_OIDC binding is not available in this runtime",
        );
    }
    const audience = studioOidcAudience(env);
    if (!options?.forceRefresh) {
        const cached = studioOidcTokenCache.get(audience);
        if (cached && cached.expiresAtMs > nowMs) {
            return cached.token;
        }
    }

    const raw = await binding.getToken({ aud: audience });
    const token = (typeof raw === "string" ? raw : raw.token).trim();
    if (!token) {
        throw new VoicettApiError(
            503,
            "studio_oidc_empty",
            "VOICETT_STUDIO_OIDC binding returned an empty token",
        );
    }

    const expMs = parseJwtExpiryMs(token);
    if (expMs !== null) {
        if (expMs - STUDIO_OIDC_EXPIRY_BUFFER_MS > nowMs) {
            studioOidcTokenCache.set(audience, {
                token,
                expiresAtMs: expMs - STUDIO_OIDC_EXPIRY_BUFFER_MS,
            });
        }
    } else {
        studioOidcTokenCache.set(audience, {
            token,
            expiresAtMs: nowMs + STUDIO_OIDC_FALLBACK_TTL_MS,
        });
    }
    return token;
}

export interface StudioActorClaimsInput {
    sub: string;
    workspaceId?: string;
    scope: string;
}

/**
 * Mints a 60-second ES256 (P-256) Studio Delegation JWT (`X-Voicett-Actor-Token`) signed by
 * `STUDIO_DELEGATION_PRIVATE_KEY` with explicit `kid` header for zero-downtime key rotation (C4).
 */
export async function mintStudioActorJwt(
    env: EnvRecord,
    claims: StudioActorClaimsInput,
    options?: { nowSec?: number },
): Promise<string> {
    const sub = claims.sub.trim();
    const scope = claims.scope.trim();
    if (!sub || !scope) {
        throw new VoicettApiError(
            400,
            "invalid_actor_claims",
            "Studio actor JWT requires non-empty sub and scope.",
        );
    }

    const rawPem = readEnvString(env, "STUDIO_DELEGATION_PRIVATE_KEY");
    if (!rawPem) {
        throw new VoicettApiError(
            503,
            "studio_delegation_key_missing",
            "STUDIO_DELEGATION_PRIVATE_KEY is not configured.",
        );
    }
    const pkcs8Bytes = decodePemPkcs8ToBytes(rawPem);
    if (!pkcs8Bytes) {
        throw new VoicettApiError(
            503,
            "studio_delegation_key_invalid",
            "STUDIO_DELEGATION_PRIVATE_KEY must be a PKCS#8 P-256 PEM private key.",
        );
    }

    let key: CryptoKey;
    try {
        key = await crypto.subtle.importKey(
            "pkcs8",
            pkcs8Bytes,
            { name: "ECDSA", namedCurve: "P-256" },
            false,
            ["sign"],
        );
    } catch {
        throw new VoicettApiError(
            503,
            "studio_delegation_key_invalid",
            "STUDIO_DELEGATION_PRIVATE_KEY could not be imported as a P-256 PKCS#8 key.",
        );
    }

    const kid = readEnvString(env, "STUDIO_DELEGATION_KEY_ID") ?? DEFAULT_STUDIO_DELEGATION_KID;
    const iat = options?.nowSec ?? Math.floor(Date.now() / 1000);
    const exp = iat + STUDIO_DELEGATION_TTL_SECONDS;
    const payload: Record<string, unknown> = {
        iss: STUDIO_DELEGATION_ISSUER,
        aud: studioOidcAudience(env),
        sub,
        scope,
        jti: generateJtiHex(),
        iat,
        exp,
    };
    if (claims.workspaceId?.trim()) {
        payload.workspace_id = claims.workspaceId.trim();
    }

    const headerB64 = base64UrlEncodeJson({ alg: "ES256", typ: "JWT", kid });
    const payloadB64 = base64UrlEncodeJson(payload);
    const signingInput = `${headerB64}.${payloadB64}`;

    const signatureBuf = await crypto.subtle.sign(
        { name: "ECDSA", hash: "SHA-256" },
        key,
        new TextEncoder().encode(signingInput),
    );
    const sigBytes = new Uint8Array(signatureBuf);
    if (sigBytes.byteLength !== 64) {
        throw new VoicettApiError(
            500,
            "studio_delegation_sign_error",
            "Unexpected ES256 signature length.",
        );
    }
    return `${signingInput}.${base64UrlEncodeBytes(sigBytes)}`;
}

export interface VerifiedStudioActorJwt {
    kid: string;
    sub: string;
    workspaceId: string;
    scope: string;
    jti: string;
    iat: number;
    exp: number;
}

/**
 * Cryptographically verifies a Studio Delegation ES256 JWT against a P-256 SPKI PEM public key.
 */
export async function verifyStudioActorJwt(
    token: string,
    publicKeyPem: string,
    options?: { expectedAudience?: string; nowSec?: number },
): Promise<{ ok: true; claims: VerifiedStudioActorJwt } | { ok: false; reason: string }> {
    const spkiBytes = decodePemSpkiToBytes(publicKeyPem);
    if (!spkiBytes) {
        return { ok: false, reason: "invalid_public_key" };
    }
    const parsed = parseJwtSegments(token);
    if (!parsed || parsed.signatureBytes.byteLength !== 64) {
        return { ok: false, reason: "malformed_jwt" };
    }
    const { headerB64, payloadB64, header, payload, signatureBytes } = parsed;
    if (
        header.alg !== "ES256" ||
        (header.typ !== undefined && header.typ !== "JWT") ||
        typeof header.kid !== "string" ||
        !header.kid.trim()
    ) {
        return { ok: false, reason: "unsupported_alg_or_kid" };
    }
    if (payload.iss !== STUDIO_DELEGATION_ISSUER) {
        return { ok: false, reason: "issuer_mismatch" };
    }
    const expectedAud = options?.expectedAudience ?? DEFAULT_STUDIO_OIDC_AUDIENCE;
    if (!audienceMatches(payload.aud, expectedAud)) {
        return { ok: false, reason: "audience_mismatch" };
    }

    const nowSec = options?.nowSec ?? Math.floor(Date.now() / 1000);
    if (
        typeof payload.iat !== "number" ||
        !Number.isFinite(payload.iat) ||
        typeof payload.exp !== "number" ||
        !Number.isFinite(payload.exp)
    ) {
        return { ok: false, reason: "missing_timestamps" };
    }
    if (payload.exp <= payload.iat || payload.exp - payload.iat > STUDIO_DELEGATION_TTL_SECONDS) {
        return { ok: false, reason: "invalid_ttl" };
    }
    if (payload.exp <= nowSec - 15) {
        return { ok: false, reason: "token_expired" };
    }
    if (payload.iat > nowSec + 15) {
        return { ok: false, reason: "token_issued_in_future" };
    }

    const sub = typeof payload.sub === "string" ? payload.sub.trim() : "";
    const scope = typeof payload.scope === "string" ? payload.scope.trim() : "";
    const jti = typeof payload.jti === "string" ? payload.jti.trim() : "";
    if (!sub || !scope || jti.length < 16) {
        return { ok: false, reason: "missing_required_claims" };
    }

    try {
        const key = await crypto.subtle.importKey(
            "spki",
            spkiBytes,
            { name: "ECDSA", namedCurve: "P-256" },
            false,
            ["verify"],
        );
        const valid = await crypto.subtle.verify(
            { name: "ECDSA", hash: "SHA-256" },
            key,
            signatureBytes,
            new TextEncoder().encode(`${headerB64}.${payloadB64}`),
        );
        if (!valid) {
            return { ok: false, reason: "invalid_signature" };
        }
    } catch {
        return { ok: false, reason: "verify_error" };
    }

    return {
        ok: true,
        claims: {
            kid: header.kid.trim(),
            sub,
            workspaceId:
                typeof payload.workspace_id === "string" ? payload.workspace_id.trim() : "",
            scope,
            jti,
            iat: payload.iat,
            exp: payload.exp,
        },
    };
}

/**
 * Calls Go `/v1/studio/*` with strict two-stage C4 authentication:
 * 1. `Authorization: Bearer <VOICETT_STUDIO_OIDC>` (`aud = https://voicett-studio.internal`)
 * 2. `X-Voicett-Actor-Token: <60s ES256 Delegation JWT>`
 */
export async function requestVoicettStudioJson<T>(
    env: EnvRecord,
    path: string,
    actor: StudioActorClaimsInput,
    options?: {
        method?: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
        body?: unknown;
        timeoutMs?: number;
        fetchImpl?: FetchLike;
    },
): Promise<T> {
    const baseUrl = readEnvString(env, "VOICETT_API_BASE_URL")?.replace(/\/+$/, "");
    if (!baseUrl) {
        throw new VoicettApiError(
            503,
            "voicett_url_missing",
            "VOICETT_API_BASE_URL is not configured",
        );
    }
    const url = resolveStudioEndpointUrl(baseUrl, path);
    const fetchImpl = options?.fetchImpl ?? fetch;
    const method = options?.method ?? "GET";
    const timeoutMs = options?.timeoutMs ?? STUDIO_REQUEST_TIMEOUT_MS;

    const execute = async (forceRefreshOidc: boolean): Promise<T> => {
        const [oidcToken, actorToken] = await Promise.all([
            acquireVoicettStudioOidcToken(env, { forceRefresh: forceRefreshOidc }),
            mintStudioActorJwt(env, actor),
        ]);
        const headers: Record<string, string> = {
            Accept: "application/json",
            Authorization: `Bearer ${oidcToken}`,
            "X-Voicett-Actor-Token": actorToken,
        };
        let bodyStr: string | undefined;
        if (options?.body !== undefined) {
            headers["Content-Type"] = "application/json";
            bodyStr = JSON.stringify(options.body);
        }

        return fetchWithTimeout(
            fetchImpl,
            url,
            { method, headers, body: bodyStr },
            timeoutMs,
            async (res) => {
                if (!res.ok) {
                    let errorCode = "upstream_http_error";
                    let errorMsg = `voicett studio API returned HTTP ${res.status}`;
                    try {
                        const errBody: unknown = await res.json();
                        if (typeof errBody === "object" && errBody !== null) {
                            const rec = errBody as Record<string, unknown>;
                            if (typeof rec.error === "string") {
                                errorCode = rec.error;
                            }
                            if (typeof rec.message === "string") {
                                errorMsg = rec.message;
                            }
                        }
                    } catch {
                        await cancelResponseBody(res);
                    }
                    throw new VoicettApiError(res.status, errorCode, errorMsg);
                }
                if (res.status === 204) {
                    await cancelResponseBody(res);
                    return undefined as T;
                }
                return (await res.json()) as T;
            },
        );
    };

    try {
        return await execute(false);
    } catch (err) {
        if (
            err instanceof VoicettApiError &&
            err.status === 401 &&
            err.code !== "invalid_actor_token" &&
            err.code !== "missing_actor_token"
        ) {
            studioOidcTokenCache.delete(studioOidcAudience(env));
            return execute(true);
        }
        throw err;
    }
}
