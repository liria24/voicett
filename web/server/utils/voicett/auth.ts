import { isRecord, readEnvString, readOidcBinding } from "../env";
import type { EnvRecord } from "../env";

const OIDC_EXPIRY_BUFFER_MS = 60_000;
const OIDC_FALLBACK_CACHE_TTL_MS = 60_000;

export class VoicettApiError extends Error {
    readonly status: number;
    readonly code: string;

    constructor(status: number, code: string, message: string) {
        super(message);
        this.name = "VoicettApiError";
        this.status = status;
        this.code = code;
    }
}

interface CachedTokenEntry {
    token: string;
    expiresAtMs: number;
}

const oidcTokenCache = new Map<string, CachedTokenEntry>();

export function clearVoicettAuthCache(): void {
    oidcTokenCache.clear();
}

function isProductionEnv(env: EnvRecord): boolean {
    const nodeEnv = readEnvString(env, "NODE_ENV");
    if (nodeEnv === "development" || nodeEnv === "test") {
        return false;
    }
    return true;
}

function parseJwtExpiryMs(token: string): number | null {
    const parts = token.split(".");
    if (parts.length !== 3) {
        return null;
    }
    const payloadPart = parts[1];
    if (!payloadPart) {
        return null;
    }
    try {
        const padded = payloadPart
            .replaceAll("-", "+")
            .replaceAll("_", "/")
            .padEnd(Math.ceil(payloadPart.length / 4) * 4, "=");
        const decoded: unknown = JSON.parse(atob(padded));
        if (isRecord(decoded) && typeof decoded.exp === "number" && Number.isFinite(decoded.exp)) {
            return decoded.exp * 1000;
        }
    } catch {
        // Non-JWT or non-JSON payload.
    }
    return null;
}

export function oidcCacheKey(env: EnvRecord): string {
    return readEnvString(env, "OIDC_AUDIENCE") ?? "__default__";
}

export function hasCachedOidcToken(env: EnvRecord): boolean {
    return oidcTokenCache.has(oidcCacheKey(env));
}

export function invalidateCachedOidcToken(env: EnvRecord): void {
    oidcTokenCache.delete(oidcCacheKey(env));
}

/**
 * Acquires a short-lived Cloudflare Workers OIDC JWT from the VOICETT_OIDC binding.
 * Reuses resolved JWT strings until 60s before `exp` (no cross-request Promise sharing).
 * Never falls back to static tokens in production.
 */
export async function acquireVoicettAuthToken(
    env: EnvRecord,
    options?: { forceRefresh?: boolean; nowMs?: number },
): Promise<string> {
    const nowMs = options?.nowMs ?? Date.now();
    const binding = readOidcBinding(env, "VOICETT_OIDC");
    if (binding) {
        const key = oidcCacheKey(env);
        if (!options?.forceRefresh) {
            const cached = oidcTokenCache.get(key);
            if (cached && cached.expiresAtMs > nowMs) {
                return cached.token;
            }
        }

        const audience = readEnvString(env, "OIDC_AUDIENCE");
        const raw = audience ? await binding.getToken({ aud: audience }) : await binding.getToken();
        const token = typeof raw === "string" ? raw : raw.token;
        if (!token || token.trim().length === 0) {
            throw new VoicettApiError(
                503,
                "oidc_empty_token",
                "OIDC token binding returned empty token",
            );
        }
        const trimmed = token.trim();
        const expMs = parseJwtExpiryMs(trimmed);
        if (expMs !== null && expMs - OIDC_EXPIRY_BUFFER_MS > nowMs) {
            oidcTokenCache.set(key, {
                token: trimmed,
                expiresAtMs: expMs - OIDC_EXPIRY_BUFFER_MS,
            });
        } else if (expMs === null) {
            oidcTokenCache.set(key, {
                token: trimmed,
                expiresAtMs: nowMs + OIDC_FALLBACK_CACHE_TTL_MS,
            });
        }
        return trimmed;
    }

    if (!isProductionEnv(env)) {
        const devToken = readEnvString(env, "DEV_LOCAL_BEARER_TOKEN");
        if (devToken) {
            return devToken;
        }
    }

    throw new VoicettApiError(
        503,
        "oidc_binding_unavailable",
        "VOICETT_OIDC binding is not available in this runtime",
    );
}
