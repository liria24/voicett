import { isRecord, readEnvCsv, readEnvString } from "./env";
import type { EnvRecord } from "./env";

const JWKS_CACHE_TTL_MS = 10 * 60_000;
const JWKS_MIN_REFRESH_INTERVAL_MS = 15_000;
const CLOCK_SKEW_SECONDS = 60;
const SNOWFLAKE_RE = /^\d{17,22}$/;
const TEAM_DOMAIN_RE = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)+$/i;

export type AccessFetchLike = (input: string, init?: RequestInit) => Promise<Response>;

interface CachedJwksEntry {
    keys: readonly JsonWebKey[];
    fetchedAtMs: number;
}

export type PreviewAccessVerificationResult =
    | { ok: true; email: string; sub: string }
    | { ok: false; reason: string };

// Stores only resolved plain JsonWebKey snapshots (never in-flight fetch Promises) to uphold
// Cloudflare Workers per-request I/O isolation.
const jwksCache = new Map<string, CachedJwksEntry>();

export function resetPreviewJwksCacheForTest(): void {
    jwksCache.clear();
}

export function isPreviewEnvironment(env: EnvRecord): boolean {
    return readEnvString(env, "VOICETT_ENV")?.toLowerCase() === "preview";
}

export function isPreviewHost(requestUrl: string): boolean {
    try {
        const hostname = new URL(requestUrl).hostname.toLowerCase();
        return hostname.endsWith(".workers.dev");
    } catch {
        return false;
    }
}

export function isPreviewRequest(env: EnvRecord, requestUrl: string): boolean {
    return isPreviewEnvironment(env) || isPreviewHost(requestUrl);
}

export function normalizeAccessTeamDomain(raw: string): string | null {
    const trimmed = raw
        .trim()
        .replace(/^https?:\/\//i, "")
        .replace(/\/+$/, "");
    if (!TEAM_DOMAIN_RE.test(trimmed)) {
        return null;
    }
    return trimmed.toLowerCase();
}

export function extractCloudflareAccessJwt(headers: Headers): string | null {
    const direct = headers.get("cf-access-jwt-assertion")?.trim();
    if (direct && direct.length > 0) {
        return direct;
    }
    const cookieHeader = headers.get("cookie");
    if (!cookieHeader) {
        return null;
    }
    for (const part of cookieHeader.split(";")) {
        const eqIdx = part.indexOf("=");
        if (eqIdx <= 0) {
            continue;
        }
        const name = part.slice(0, eqIdx).trim();
        if (name === "CF_Authorization") {
            const value = part.slice(eqIdx + 1).trim();
            return value.length > 0 ? value : null;
        }
    }
    return null;
}

export function resolvePreviewOwnerDiscordId(env: EnvRecord): string | null {
    for (const candidate of readEnvCsv(env, "OWNER_USER_IDS")) {
        if (SNOWFLAKE_RE.test(candidate)) {
            return candidate;
        }
    }
    return null;
}

export function resolvePreviewAccessConfig(env: EnvRecord): {
    teamDomain: string;
    expectedAud: string;
    allowedEmails: readonly string[];
} | null {
    const rawDomain = readEnvString(env, "CF_ACCESS_TEAM_DOMAIN");
    const expectedAud = readEnvString(env, "CF_ACCESS_PREVIEW_AUD");
    const allowedEmails = readEnvCsv(env, "CF_ACCESS_PREVIEW_ALLOWED_EMAILS").map((e) =>
        e.toLowerCase(),
    );
    if (!rawDomain || !expectedAud || allowedEmails.length === 0) {
        return null;
    }
    const teamDomain = normalizeAccessTeamDomain(rawDomain);
    if (!teamDomain) {
        return null;
    }
    return { teamDomain, expectedAud, allowedEmails };
}

function decodeBase64UrlToBytes(input: string): Uint8Array<ArrayBuffer> | null {
    if (!/^[A-Za-z0-9_-]+$/.test(input)) {
        return null;
    }
    const padded =
        input.replaceAll("-", "+").replaceAll("_", "/") + "=".repeat((4 - (input.length % 4)) % 4);
    try {
        const binary = atob(padded);
        const buffer = new ArrayBuffer(binary.length);
        const bytes = new Uint8Array(buffer);
        for (let i = 0; i < binary.length; i++) {
            bytes[i] = binary.charCodeAt(i);
        }
        return bytes;
    } catch {
        return null;
    }
}

function decodeJwtJsonPart(segment: string): Record<string, unknown> | null {
    const bytes = decodeBase64UrlToBytes(segment);
    if (!bytes) {
        return null;
    }
    try {
        const parsed: unknown = JSON.parse(new TextDecoder().decode(bytes));
        return isRecord(parsed) ? parsed : null;
    } catch {
        return null;
    }
}

function audienceMatches(aud: unknown, expectedAud: string): boolean {
    if (typeof aud === "string") {
        return aud === expectedAud;
    }
    if (Array.isArray(aud)) {
        return aud.some((entry) => typeof entry === "string" && entry === expectedAud);
    }
    return false;
}

async function fetchJwksKeys(
    teamDomain: string,
    fetchImpl: AccessFetchLike,
): Promise<readonly JsonWebKey[] | null> {
    const url = `https://${teamDomain}/cdn-cgi/access/certs`;
    try {
        const res = await fetchImpl(url, {
            method: "GET",
            headers: {
                Accept: "application/json",
                "User-Agent": "voicett-web-preview-guard",
            },
        });
        if (!res.ok) {
            return null;
        }
        const raw: unknown = await res.json();
        if (!isRecord(raw) || !Array.isArray(raw.keys)) {
            return null;
        }
        const keys: JsonWebKey[] = [];
        for (const item of raw.keys) {
            if (
                isRecord(item) &&
                item.kty === "RSA" &&
                typeof item.n === "string" &&
                typeof item.e === "string"
            ) {
                keys.push(item);
            }
        }
        return keys;
    } catch {
        return null;
    }
}

async function resolveSigningJwk(
    teamDomain: string,
    kid: string,
    nowMs: number,
    fetchImpl: AccessFetchLike,
): Promise<JsonWebKey | null> {
    const cached = jwksCache.get(teamDomain);
    if (cached && nowMs - cached.fetchedAtMs < JWKS_CACHE_TTL_MS) {
        const match = cached.keys.find((key) => Reflect.get(key, "kid") === kid);
        if (match) {
            return match;
        }
        if (nowMs - cached.fetchedAtMs < JWKS_MIN_REFRESH_INTERVAL_MS) {
            return null;
        }
    }

    const freshKeys = await fetchJwksKeys(teamDomain, fetchImpl);
    if (!freshKeys) {
        return null;
    }
    jwksCache.set(teamDomain, { keys: freshKeys, fetchedAtMs: nowMs });
    return freshKeys.find((key) => Reflect.get(key, "kid") === kid) ?? null;
}

/**
 * Cryptographically verifies a Cloudflare Access RS256 JWT (`Cf-Access-Jwt-Assertion` or
 * `CF_Authorization`) against the Zero Trust organization's public JWKS endpoint.
 * Always fails closed when audience, issuer, timestamps, signature, or owner email allowlist
 * do not strictly match.
 */
export async function verifyCloudflareAccessJwt(
    token: string,
    options: {
        teamDomain: string;
        expectedAud: string;
        allowedEmails: readonly string[];
        nowMs?: number;
        fetchImpl?: AccessFetchLike;
    },
): Promise<PreviewAccessVerificationResult> {
    const teamDomain = normalizeAccessTeamDomain(options.teamDomain);
    if (!teamDomain || !options.expectedAud || options.allowedEmails.length === 0) {
        return { ok: false, reason: "invalid_config" };
    }

    const parts = token.split(".");
    if (parts.length !== 3) {
        return { ok: false, reason: "malformed_jwt" };
    }
    const [headerB64, payloadB64, signatureB64] = parts;
    if (!headerB64 || !payloadB64 || !signatureB64) {
        return { ok: false, reason: "malformed_jwt" };
    }

    const header = decodeJwtJsonPart(headerB64);
    const payload = decodeJwtJsonPart(payloadB64);
    const signatureBytes = decodeBase64UrlToBytes(signatureB64);
    if (!header || !payload || !signatureBytes) {
        return { ok: false, reason: "malformed_jwt" };
    }

    if (header.alg !== "RS256" || typeof header.kid !== "string" || header.kid.trim() === "") {
        return { ok: false, reason: "unsupported_alg_or_kid" };
    }

    const expectedIss = `https://${teamDomain}`;
    if (payload.iss !== expectedIss) {
        return { ok: false, reason: "issuer_mismatch" };
    }
    if (!audienceMatches(payload.aud, options.expectedAud)) {
        return { ok: false, reason: "audience_mismatch" };
    }

    const nowMs = options.nowMs ?? Date.now();
    const nowSec = Math.floor(nowMs / 1000);
    if (typeof payload.exp !== "number" || !Number.isFinite(payload.exp)) {
        return { ok: false, reason: "missing_exp" };
    }
    if (payload.exp <= nowSec - CLOCK_SKEW_SECONDS) {
        return { ok: false, reason: "token_expired" };
    }
    if (typeof payload.nbf === "number" && payload.nbf > nowSec + CLOCK_SKEW_SECONDS) {
        return { ok: false, reason: "token_not_yet_valid" };
    }

    const rawEmail = typeof payload.email === "string" ? payload.email.trim().toLowerCase() : "";
    if (!rawEmail) {
        return { ok: false, reason: "missing_email" };
    }
    const allowedSet = new Set(options.allowedEmails.map((e) => e.trim().toLowerCase()));
    if (!allowedSet.has(rawEmail)) {
        return { ok: false, reason: "email_not_allowed" };
    }

    const fetchImpl: AccessFetchLike = options.fetchImpl ?? ((url, init) => fetch(url, init));
    const jwk = await resolveSigningJwk(teamDomain, header.kid, nowMs, fetchImpl);
    if (!jwk) {
        return { ok: false, reason: "signing_key_not_found" };
    }

    try {
        const cryptoKey = await crypto.subtle.importKey(
            "jwk",
            jwk,
            { name: "RSASSA-PKCS1-v1_5", hash: "SHA-256" },
            false,
            ["verify"],
        );
        const signingInput = new TextEncoder().encode(`${headerB64}.${payloadB64}`);
        const valid = await crypto.subtle.verify(
            "RSASSA-PKCS1-v1_5",
            cryptoKey,
            signatureBytes,
            signingInput,
        );
        if (!valid) {
            return { ok: false, reason: "invalid_signature" };
        }
    } catch {
        return { ok: false, reason: "verify_error" };
    }

    const sub = typeof payload.sub === "string" ? payload.sub : rawEmail;
    return { ok: true, email: rawEmail, sub };
}
