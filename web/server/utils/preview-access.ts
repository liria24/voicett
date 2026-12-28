import { readEnvCsv, readEnvString } from "./env";
import type { EnvRecord } from "./env";
import type { HttpFetchLike } from "./http-client";
import {
    audienceMatches,
    createRsaJwksResolver,
    parseJwtSegments,
    verifyRs256Signature,
} from "./jwt";

const JWKS_CACHE_TTL_MS = 10 * 60_000;
const JWKS_MIN_REFRESH_INTERVAL_MS = 15_000;
const CLOCK_SKEW_SECONDS = 60;
const SNOWFLAKE_RE = /^\d{17,22}$/;
const TEAM_DOMAIN_RE = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)+$/i;

export type AccessFetchLike = HttpFetchLike;

export type PreviewAccessVerificationResult =
    | { ok: true; email: string; sub: string }
    | { ok: false; reason: string };

// Stores only resolved plain JsonWebKey snapshots (never in-flight fetch Promises) to uphold
// Cloudflare Workers per-request I/O isolation.
const previewJwksResolver = createRsaJwksResolver({
    ttlMs: JWKS_CACHE_TTL_MS,
    minRefreshIntervalMs: JWKS_MIN_REFRESH_INTERVAL_MS,
    failCooldownMs: JWKS_MIN_REFRESH_INTERVAL_MS,
    userAgent: "voicett-web-preview-guard",
});

export function resetPreviewJwksCacheForTest(): void {
    previewJwksResolver.resetForTest();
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

    const parsed = parseJwtSegments(token);
    if (!parsed) {
        return { ok: false, reason: "malformed_jwt" };
    }
    const { headerB64, payloadB64, header, payload, signatureBytes } = parsed;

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
    if (payload.nbf !== undefined) {
        if (typeof payload.nbf !== "number" || !Number.isFinite(payload.nbf)) {
            return { ok: false, reason: "invalid_nbf" };
        }
        if (payload.nbf > nowSec + CLOCK_SKEW_SECONDS) {
            return { ok: false, reason: "token_not_yet_valid" };
        }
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
    const jwksUrl = `https://${teamDomain}/cdn-cgi/access/certs`;
    const jwk = await previewJwksResolver.resolveKey(jwksUrl, header.kid, nowMs, fetchImpl);
    if (!jwk) {
        return { ok: false, reason: "signing_key_not_found" };
    }

    const sigCheck = await verifyRs256Signature(jwk, headerB64, payloadB64, signatureBytes);
    if (!sigCheck.ok) {
        return sigCheck;
    }

    const sub = typeof payload.sub === "string" ? payload.sub : rawEmail;
    return { ok: true, email: rawEmail, sub };
}
