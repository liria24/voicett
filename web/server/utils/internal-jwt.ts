import { isRecord, readEnvString } from "./env";
import type { EnvRecord } from "./env";
import { normalizePrivateKeyPem } from "./source-control/config";

export type InternalJwtFetchLike = (input: string, init?: RequestInit) => Promise<Response>;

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

interface CachedJwks {
    keys: readonly JsonWebKey[];
    fetchedAtMs: number;
}

// Workers-safe: store ONLY resolved plain values, never in-flight fetch Promises.
const ghaJwksCache = new Map<string, CachedJwks>();
const ghaJwksFailCooldown = new Map<string, number>();
const seenBotSyncJtis = new Map<string, number>();

export function resetInternalJwtCachesForTest(): void {
    ghaJwksCache.clear();
    ghaJwksFailCooldown.clear();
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

function decodePemSpkiToBytes(pem: string): Uint8Array<ArrayBuffer> | null {
    const normalized = normalizePrivateKeyPem(pem);
    const match = /-----BEGIN PUBLIC KEY-----([\s\S]+?)-----END PUBLIC KEY-----/.exec(normalized);
    if (!match?.[1]) {
        return null;
    }
    const b64 = match[1].replaceAll(/\s+/g, "");
    try {
        const binary = atob(b64);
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

async function fetchGitHubOidcJwks(
    jwksUrl: string,
    fetchImpl: InternalJwtFetchLike,
): Promise<readonly JsonWebKey[] | null> {
    try {
        const res = await fetchImpl(jwksUrl, {
            method: "GET",
            headers: {
                Accept: "application/json",
                "User-Agent": "voicett-web-oidc-verifier/1.0",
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

async function resolveGitHubOidcJwk(
    jwksUrl: string,
    kid: string,
    nowMs: number,
    fetchImpl: InternalJwtFetchLike,
): Promise<JsonWebKey | null> {
    const cached = ghaJwksCache.get(jwksUrl);
    if (cached && nowMs - cached.fetchedAtMs < JWKS_CACHE_TTL_MS) {
        const match = cached.keys.find((key) => Reflect.get(key, "kid") === kid);
        if (match) {
            return match;
        }
        if (nowMs - cached.fetchedAtMs < JWKS_MIN_REFRESH_INTERVAL_MS) {
            return null;
        }
    }
    const lastFailMs = ghaJwksFailCooldown.get(jwksUrl);
    if (lastFailMs !== undefined && nowMs - lastFailMs < JWKS_MIN_REFRESH_INTERVAL_MS) {
        return null;
    }
    const freshKeys = await fetchGitHubOidcJwks(jwksUrl, fetchImpl);
    if (!freshKeys) {
        ghaJwksFailCooldown.set(jwksUrl, nowMs);
        return null;
    }
    ghaJwksFailCooldown.delete(jwksUrl);
    ghaJwksCache.set(jwksUrl, { keys: freshKeys, fetchedAtMs: nowMs });
    return freshKeys.find((key) => Reflect.get(key, "kid") === kid) ?? null;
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
    const jwk = await resolveGitHubOidcJwk(
        options?.jwksUrl ?? GHA_OIDC_JWKS_URL,
        header.kid,
        nowMs,
        fetchImpl,
    );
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
    | { ok: true; sub: string; jti: string }
    | { ok: false; reason: string };

/**
 * Verifies a short-lived ES256 (P-256) JWT signed by the Go voicett Bot
 * for post-publish cache/GitHub synchronization after Discord review publishing.
 */
export async function verifyBotSyncEs256Jwt(
    token: string,
    publicKeyPem: string,
    options?: {
        nowMs?: number;
        expectedSubject?: string;
    },
): Promise<BotSyncJwtResult> {
    const spkiBytes = decodePemSpkiToBytes(publicKeyPem);
    if (!spkiBytes) {
        return { ok: false, reason: "invalid_public_key" };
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
    if (!header || !payload || !signatureBytes || signatureBytes.length !== 64) {
        return { ok: false, reason: "malformed_jwt" };
    }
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
    if (
        typeof payload.exp !== "number" ||
        !Number.isFinite(payload.exp) ||
        typeof payload.iat !== "number" ||
        !Number.isFinite(payload.iat)
    ) {
        return { ok: false, reason: "missing_timestamps" };
    }
    if (payload.exp - payload.iat > BOT_SYNC_MAX_TTL_SEC || payload.exp <= payload.iat) {
        return { ok: false, reason: "token_ttl_too_long" };
    }
    if (payload.exp <= nowSec - CLOCK_SKEW_SECONDS) {
        return { ok: false, reason: "token_expired" };
    }
    if (payload.iat > nowSec + CLOCK_SKEW_SECONDS) {
        return { ok: false, reason: "token_issued_in_future" };
    }

    const jti = typeof payload.jti === "string" ? payload.jti.trim() : "";
    if (!jti || jti.length < 16) {
        return { ok: false, reason: "missing_jti" };
    }

    // Prune expired replay entries and reject reused jti within this isolate.
    for (const [key, expSec] of seenBotSyncJtis) {
        if (expSec <= nowSec - CLOCK_SKEW_SECONDS) {
            seenBotSyncJtis.delete(key);
        }
    }
    if (seenBotSyncJtis.has(jti)) {
        return { ok: false, reason: "replayed_jti" };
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

    if (seenBotSyncJtis.size >= MAX_REPLAY_JTI_ENTRIES) {
        const oldest = seenBotSyncJtis.keys().next().value;
        if (oldest) {
            seenBotSyncJtis.delete(oldest);
        }
    }
    seenBotSyncJtis.set(jti, payload.exp);
    return { ok: true, sub, jti };
}
