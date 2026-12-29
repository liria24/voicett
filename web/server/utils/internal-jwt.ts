import { lt } from "drizzle-orm";
import { HTTPError, readBody } from "vite-hub/server";
import type { H3Event } from "vite-hub/server";

import { internalJwtReplays } from "../databases/default";
import { isUniqueConstraintError, resolveAppDatabase, toAppDatabase } from "./d1";
import type { VoicettDatabaseInput } from "./d1";
import { setBoundedMapEntry } from "./edge-cache";
import { isRecord, readEnvString } from "./env";
import type { EnvRecord } from "./env";
import type { HttpFetchLike } from "./http-client";
import {
    audienceMatches,
    createRsaJwksResolver,
    decodeBase64ToBytes,
    parseJwtSegments,
    verifyRs256Signature,
} from "./jwt";
import { getRuntimeEnv } from "./runtime-env";
import { normalizePrivateKeyPem } from "./source-control/config";

export type InternalJwtFetchLike = HttpFetchLike;

const GHA_OIDC_ISSUER = "https://token.actions.githubusercontent.com";
const GHA_OIDC_JWKS_URL = "https://token.actions.githubusercontent.com/.well-known/jwks";
const GHA_DEFAULT_REPO = "liria24/voicett";
const GHA_DEFAULT_WORKFLOW_PATH = ".github/workflows/changelog-draft.yml";

const BOT_SYNC_ISSUER = "voicett-bot";
const BOT_SYNC_AUDIENCE = "voicett-web-sync";
const BOT_SYNC_MAX_TTL_SEC = 120;

const JWKS_CACHE_TTL_MS = 10 * 60_000;
const JWKS_MIN_REFRESH_INTERVAL_MS = 15_000;
const CLOCK_SKEW_SECONDS = 30;
const MAX_REPLAY_JTI_ENTRIES = 512;

// Workers-safe: store ONLY resolved plain values, never in-flight fetch Promises.
const ghaJwksResolver = createRsaJwksResolver({
    ttlMs: JWKS_CACHE_TTL_MS,
    minRefreshIntervalMs: JWKS_MIN_REFRESH_INTERVAL_MS,
    failCooldownMs: JWKS_MIN_REFRESH_INTERVAL_MS,
    userAgent: "voicett-web-oidc-verifier/1.0",
});
const seenBotSyncJtis = new Map<string, number>();

export function resetInternalJwtCachesForTest(): void {
    ghaJwksResolver.resetForTest();
    seenBotSyncJtis.clear();
}

export function extractBearerToken(headers: Headers): string | null {
    const auth = headers.get("authorization")?.trim();
    if (!auth) {
        return null;
    }
    const match = /^Bearer\s+(.+)$/i.exec(auth);
    const token = match?.[1]?.trim();
    return token && token.length > 0 ? token : null;
}

function decodePemSpkiToBytes(pem: string): Uint8Array<ArrayBuffer> | null {
    const normalized = normalizePrivateKeyPem(pem);
    const match = /-----BEGIN PUBLIC KEY-----([\s\S]+?)-----END PUBLIC KEY-----/.exec(normalized);
    if (!match?.[1]) {
        return null;
    }
    return decodeBase64ToBytes(match[1].replaceAll(/\s+/g, ""));
}

export interface GitHubActionsOidcConfig {
    expectedAudience: string;
    allowedRepo: string;
    expectedWorkflowRefPrefix: string;
}

export function resolveGitHubActionsOidcConfig(env: EnvRecord): GitHubActionsOidcConfig | null {
    const publicBaseUrl = readEnvString(env, "PUBLIC_BASE_URL")?.replace(/\/+$/, "");
    const expectedAudience =
        readEnvString(env, "GITHUB_ACTIONS_OIDC_AUDIENCE") ??
        (publicBaseUrl ? `${publicBaseUrl}/api/internal/changelog` : undefined);
    if (!expectedAudience) {
        return null;
    }
    const allowedRepo = readEnvString(env, "GITHUB_ACTIONS_ALLOWED_REPO") ?? GHA_DEFAULT_REPO;
    const explicitWorkflowRef = readEnvString(env, "GITHUB_ACTIONS_WORKFLOW_REF");
    const expectedWorkflowRefPrefix =
        explicitWorkflowRef ?? `${allowedRepo}/${GHA_DEFAULT_WORKFLOW_PATH}@refs/heads/main`;
    return {
        expectedAudience,
        allowedRepo,
        expectedWorkflowRefPrefix,
    };
}

export type GitHubActionsOidcResult =
    | {
          ok: true;
          repository: string;
          actor: string;
          runId: string;
          jobWorkflowRef: string;
          sha: string;
      }
    | { ok: false; reason: string };

/**
 * Cryptographically verifies a GitHub Actions OIDC RS256 JWT against GitHub's JWKS endpoint.
 * Strictly validates `iss`, `aud`, `repository`, `job_workflow_ref`, `exp`, and `nbf`.
 */
export async function verifyGitHubActionsOidcJwt(
    token: string,
    config: GitHubActionsOidcConfig,
    options?: {
        nowMs?: number;
        jwksUrl?: string;
        fetchImpl?: InternalJwtFetchLike;
    },
): Promise<GitHubActionsOidcResult> {
    const parsed = parseJwtSegments(token);
    if (!parsed) {
        return { ok: false, reason: "malformed_jwt" };
    }
    const { headerB64, payloadB64, header, payload, signatureBytes } = parsed;
    if (header.alg !== "RS256" || typeof header.kid !== "string" || !header.kid.trim()) {
        return { ok: false, reason: "unsupported_alg_or_kid" };
    }
    if (payload.iss !== GHA_OIDC_ISSUER) {
        return { ok: false, reason: "issuer_mismatch" };
    }
    if (!audienceMatches(payload.aud, config.expectedAudience)) {
        return { ok: false, reason: "audience_mismatch" };
    }

    const nowMs = options?.nowMs ?? Date.now();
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

    const repository = typeof payload.repository === "string" ? payload.repository.trim() : "";
    if (repository.toLowerCase() !== config.allowedRepo.toLowerCase()) {
        return { ok: false, reason: "repository_mismatch" };
    }

    const jobWorkflowRef =
        typeof payload.job_workflow_ref === "string" ? payload.job_workflow_ref.trim() : "";
    const workflowMatches = config.expectedWorkflowRefPrefix.endsWith("@")
        ? jobWorkflowRef.toLowerCase().startsWith(config.expectedWorkflowRefPrefix.toLowerCase())
        : jobWorkflowRef.toLowerCase() === config.expectedWorkflowRefPrefix.toLowerCase();
    if (!jobWorkflowRef || !workflowMatches) {
        return { ok: false, reason: "workflow_ref_mismatch" };
    }

    const fetchImpl: InternalJwtFetchLike = options?.fetchImpl ?? ((url, init) => fetch(url, init));
    const jwk = await ghaJwksResolver.resolveKey(
        options?.jwksUrl ?? GHA_OIDC_JWKS_URL,
        header.kid,
        nowMs,
        fetchImpl,
    );
    if (!jwk) {
        return { ok: false, reason: "signing_key_not_found" };
    }

    const sigCheck = await verifyRs256Signature(jwk, headerB64, payloadB64, signatureBytes);
    if (!sigCheck.ok) {
        return sigCheck;
    }

    return {
        ok: true,
        repository,
        actor: typeof payload.actor === "string" ? payload.actor : "github-actions",
        runId: typeof payload.run_id === "string" ? payload.run_id : "",
        jobWorkflowRef,
        sha: typeof payload.sha === "string" ? payload.sha : "",
    };
}

export type BotSyncJwtResult =
    | { ok: true; sub: string; jti: string; exp: number }
    | { ok: false; reason: string };

export async function sha256HexUtf8(raw: string): Promise<string> {
    const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(raw));
    let out = "";
    for (const byte of new Uint8Array(digest)) {
        out += byte.toString(16).padStart(2, "0");
    }
    return out;
}

function constantTimeEqualHex(a: string, b: string): boolean {
    if (a.length !== b.length) {
        return false;
    }
    let diff = 0;
    for (let i = 0; i < a.length; i++) {
        diff |= a.charCodeAt(i) ^ b.charCodeAt(i);
    }
    return diff === 0;
}

/**
 * Atomically records a single-use `jti` in D1 `internal_jwt_replays` across all Cloudflare Workers
 * isolates and prunes expired replay rows lazily (H-2). Returns `false` if already seen.
 */
export async function recordInternalJwtReplayD1(
    dbInput: VoicettDatabaseInput,
    jti: string,
    expiresAtSec: number,
    nowSec = Math.floor(Date.now() / 1000),
): Promise<boolean> {
    const db = toAppDatabase(dbInput);
    try {
        await db.batch([
            db.delete(internalJwtReplays).where(lt(internalJwtReplays.expiresAt, nowSec)),
            db.insert(internalJwtReplays).values({
                jti,
                expiresAt: expiresAtSec + CLOCK_SKEW_SECONDS,
            }),
        ]);
        return true;
    } catch (err) {
        if (isUniqueConstraintError(err)) {
            return false;
        }
        throw err;
    }
}

/**
 * Verifies a short-lived ES256 (P-256) JWT signed by the Go voicett Bot.
 * Supports optional SHA-256 request body binding (`bh` claim), tighter `maxTtlSec`, and
 * cross-isolate D1 replay rejection via `d1ReplayDb` (H-2).
 */
export async function verifyBotSyncEs256Jwt(
    token: string,
    publicKeyPem: string,
    options?: {
        nowMs?: number;
        expectedSubject?: string;
        expectedBodySha256Hex?: string;
        maxTtlSec?: number;
        d1ReplayDb?: VoicettDatabaseInput | null;
    },
): Promise<BotSyncJwtResult> {
    const spkiBytes = decodePemSpkiToBytes(publicKeyPem);
    if (!spkiBytes) {
        return { ok: false, reason: "invalid_public_key" };
    }

    const parsed = parseJwtSegments(token);
    if (!parsed || parsed.signatureBytes.length !== 64) {
        return { ok: false, reason: "malformed_jwt" };
    }
    const { headerB64, payloadB64, header, payload, signatureBytes } = parsed;
    if (header.alg !== "ES256") {
        return { ok: false, reason: "unsupported_alg" };
    }
    if (payload.iss !== BOT_SYNC_ISSUER) {
        return { ok: false, reason: "issuer_mismatch" };
    }
    if (!audienceMatches(payload.aud, BOT_SYNC_AUDIENCE)) {
        return { ok: false, reason: "audience_mismatch" };
    }
    const sub = typeof payload.sub === "string" ? payload.sub.trim() : "";
    const expectedSub = options?.expectedSubject ?? "changelog-post-publish";
    if (!sub || sub !== expectedSub) {
        return { ok: false, reason: "subject_mismatch" };
    }

    const nowMs = options?.nowMs ?? Date.now();
    const nowSec = Math.floor(nowMs / 1000);
    const maxTtlSec = options?.maxTtlSec ?? BOT_SYNC_MAX_TTL_SEC;
    if (
        typeof payload.exp !== "number" ||
        !Number.isFinite(payload.exp) ||
        typeof payload.iat !== "number" ||
        !Number.isFinite(payload.iat)
    ) {
        return { ok: false, reason: "missing_timestamps" };
    }
    if (payload.exp - payload.iat > maxTtlSec || payload.exp <= payload.iat) {
        return { ok: false, reason: "token_ttl_too_long" };
    }
    if (payload.exp <= nowSec - CLOCK_SKEW_SECONDS) {
        return { ok: false, reason: "token_expired" };
    }
    if (payload.iat > nowSec + CLOCK_SKEW_SECONDS) {
        return { ok: false, reason: "token_issued_in_future" };
    }

    if (options?.expectedBodySha256Hex !== undefined) {
        const claimedHash = typeof payload.bh === "string" ? payload.bh.trim().toLowerCase() : "";
        if (
            claimedHash.length !== 64 ||
            !constantTimeEqualHex(claimedHash, options.expectedBodySha256Hex.toLowerCase())
        ) {
            return { ok: false, reason: "body_hash_mismatch" };
        }
    }

    const jti = typeof payload.jti === "string" ? payload.jti.trim() : "";
    if (!jti || jti.length < 16) {
        return { ok: false, reason: "missing_jti" };
    }

    const replayCutoffMs = nowMs - CLOCK_SKEW_SECONDS * 1000;
    const existingExpMs = seenBotSyncJtis.get(jti);
    if (existingExpMs !== undefined) {
        if (existingExpMs > replayCutoffMs) {
            return { ok: false, reason: "replayed_jti" };
        }
        seenBotSyncJtis.delete(jti);
    }

    try {
        const cryptoKey = await crypto.subtle.importKey(
            "spki",
            spkiBytes,
            { name: "ECDSA", namedCurve: "P-256" },
            false,
            ["verify"],
        );
        const signingInput = new TextEncoder().encode(`${headerB64}.${payloadB64}`);
        const valid = await crypto.subtle.verify(
            { name: "ECDSA", hash: "SHA-256" },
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

    const postVerifyExpMs = seenBotSyncJtis.get(jti);
    if (postVerifyExpMs !== undefined && postVerifyExpMs > replayCutoffMs) {
        return { ok: false, reason: "replayed_jti" };
    }

    if (options?.d1ReplayDb) {
        try {
            const fresh = await recordInternalJwtReplayD1(
                options.d1ReplayDb,
                jti,
                Math.floor(payload.exp),
                nowSec,
            );
            if (!fresh) {
                return { ok: false, reason: "replayed_jti" };
            }
        } catch {
            return { ok: false, reason: "replay_store_error" };
        }
    }

    setBoundedMapEntry(seenBotSyncJtis, jti, payload.exp * 1000, MAX_REPLAY_JTI_ENTRIES, {
        nowMs: replayCutoffMs,
        getExpiresAt: (expMs) => expMs,
    });
    return { ok: true, sub, jti, exp: Math.floor(payload.exp) };
}

async function readInternalJsonObjectBody(event: H3Event): Promise<Record<string, unknown>> {
    const rawBody: unknown = await readBody(event);
    if (!isRecord(rawBody)) {
        throw new HTTPError({ status: 400, message: "Request body must be a JSON object." });
    }
    return rawBody;
}

/**
 * Verifies a GitHub Actions OIDC Bearer request and parses its JSON object body.
 */
export async function requireGitHubActionsOidcRequest(event: H3Event): Promise<{
    env: EnvRecord;
    verified: Extract<GitHubActionsOidcResult, { ok: true }>;
    body: Record<string, unknown>;
}> {
    const env = getRuntimeEnv(event);
    const oidcConfig = resolveGitHubActionsOidcConfig(env);
    if (!oidcConfig) {
        throw new HTTPError({
            status: 503,
            message: "GitHub Actions OIDC verification is not configured.",
        });
    }

    const token = extractBearerToken(event.req.headers);
    if (!token) {
        throw new HTTPError({ status: 401, message: "Missing OIDC Bearer token." });
    }
    const verified = await verifyGitHubActionsOidcJwt(token, oidcConfig);
    if (!verified.ok) {
        throw new HTTPError({
            status: 403,
            message: `OIDC token rejected (${verified.reason}).`,
        });
    }

    return {
        env,
        verified,
        body: await readInternalJsonObjectBody(event),
    };
}

/**
 * Verifies a Go Bot ES256 sync Bearer request and parses its JSON object body.
 */
export async function requireBotSyncRequest(
    event: H3Event,
    expectedSubject: string,
): Promise<{
    env: EnvRecord;
    verified: Extract<BotSyncJwtResult, { ok: true }>;
    body: Record<string, unknown>;
}> {
    const env = getRuntimeEnv(event);
    const publicKeyPem = readEnvString(env, "BOT_SYNC_PUBLIC_KEY");
    if (!publicKeyPem) {
        throw new HTTPError({
            status: 503,
            message: "BOT_SYNC_PUBLIC_KEY is not configured.",
        });
    }

    const token = extractBearerToken(event.req.headers);
    if (!token) {
        throw new HTTPError({ status: 401, message: "Missing Bearer token." });
    }
    const verified = await verifyBotSyncEs256Jwt(token, publicKeyPem, { expectedSubject });
    if (!verified.ok) {
        throw new HTTPError({
            status: 403,
            message: `Bot sync token rejected (${verified.reason}).`,
        });
    }

    return {
        env,
        verified,
        body: await readInternalJsonObjectBody(event),
    };
}

/**
 * Verifies a high-sensitivity Go Bot ES256 request (such as `/api/internal/stream-tokens/refresh`)
 * with strict SHA-256 request-body hash binding (`bh`), 60s max TTL, and atomic cross-isolate
 * D1 `jti` replay protection (H-2).
 */
export async function requireBotSyncBoundRequest(
    event: H3Event,
    expectedSubject: string,
    options?: { maxTtlSec?: number },
): Promise<{
    env: EnvRecord;
    verified: Extract<BotSyncJwtResult, { ok: true }>;
    body: Record<string, unknown>;
}> {
    const env = getRuntimeEnv(event);
    const publicKeyPem = readEnvString(env, "BOT_SYNC_PUBLIC_KEY");
    if (!publicKeyPem) {
        throw new HTTPError({
            status: 503,
            message: "BOT_SYNC_PUBLIC_KEY is not configured.",
        });
    }
    const db = resolveAppDatabase(env);
    if (!db) {
        throw new HTTPError({ status: 503, message: "Database binding is not available." });
    }

    const token = extractBearerToken(event.req.headers);
    if (!token) {
        throw new HTTPError({ status: 401, message: "Missing Bearer token." });
    }

    let rawText: string;
    try {
        rawText = await event.req.text();
    } catch {
        throw new HTTPError({ status: 400, message: "Failed to read request body." });
    }
    if (rawText.length > 16 * 1024) {
        throw new HTTPError({ status: 413, message: "Request body exceeds size limit." });
    }

    let parsedBody: unknown;
    try {
        parsedBody = JSON.parse(rawText);
    } catch {
        throw new HTTPError({ status: 400, message: "Request body must be valid JSON." });
    }
    if (!isRecord(parsedBody)) {
        throw new HTTPError({ status: 400, message: "Request body must be a JSON object." });
    }

    const expectedBodySha256Hex = await sha256HexUtf8(rawText);
    const verified = await verifyBotSyncEs256Jwt(token, publicKeyPem, {
        expectedSubject,
        expectedBodySha256Hex,
        maxTtlSec: options?.maxTtlSec ?? 60,
        d1ReplayDb: db,
    });
    if (!verified.ok) {
        throw new HTTPError({
            status: 403,
            message: `Bot sync token rejected (${verified.reason}).`,
        });
    }

    return {
        env,
        verified,
        body: parsedBody,
    };
}
