import { setBoundedMapEntry } from "./edge-cache";
import { isRecord } from "./env";
import { fetchJsonWithTimeout } from "./http-client";
import type { HttpFetchLike } from "./http-client";

const DEFAULT_JWKS_TIMEOUT_MS = 5_000;
const MAX_JWKS_CACHE_ENTRIES = 16;

export interface ParsedJwtSegments {
    headerB64: string;
    payloadB64: string;
    header: Record<string, unknown>;
    payload: Record<string, unknown>;
    signatureBytes: Uint8Array<ArrayBuffer>;
}

/**
 * Decodes a standard base64 string into an `ArrayBuffer`-backed `Uint8Array`.
 */
export function decodeBase64ToBytes(b64: string): Uint8Array<ArrayBuffer> | null {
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

/**
 * Decodes an unpadded base64url segment into an `ArrayBuffer`-backed `Uint8Array`.
 */
export function decodeBase64UrlToBytes(input: string): Uint8Array<ArrayBuffer> | null {
    if (!/^[A-Za-z0-9_-]+$/.test(input)) {
        return null;
    }
    const padded =
        input.replaceAll("-", "+").replaceAll("_", "/") + "=".repeat((4 - (input.length % 4)) % 4);
    return decodeBase64ToBytes(padded);
}

/**
 * Decodes a base64url-encoded JWT header or payload JSON object.
 */
export function decodeJwtJsonPart(segment: string): Record<string, unknown> | null {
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

/**
 * Splits and decodes a compact JWS (`header.payload.signature`) without verifying claims or signature.
 */
export function parseJwtSegments(token: string): ParsedJwtSegments | null {
    const parts = token.split(".");
    if (parts.length !== 3) {
        return null;
    }
    const [headerB64, payloadB64, signatureB64] = parts;
    if (!headerB64 || !payloadB64 || !signatureB64) {
        return null;
    }
    const header = decodeJwtJsonPart(headerB64);
    const payload = decodeJwtJsonPart(payloadB64);
    const signatureBytes = decodeBase64UrlToBytes(signatureB64);
    if (!header || !payload || !signatureBytes) {
        return null;
    }
    return { headerB64, payloadB64, header, payload, signatureBytes };
}

/**
 * Extracts the `exp` claim from a compact JWT in Unix milliseconds without signature verification.
 */
export function parseJwtExpiryMs(token: string): number | null {
    const parts = token.split(".");
    if (parts.length !== 3 || !parts[1]) {
        return null;
    }
    const payload = decodeJwtJsonPart(parts[1]);
    if (!payload) {
        return null;
    }
    const exp = payload.exp;
    return typeof exp === "number" && Number.isFinite(exp) ? exp * 1000 : null;
}

/**
 * Checks whether a JWT `aud` claim (string or string array) matches `expectedAud`.
 */
export function audienceMatches(aud: unknown, expectedAud: string): boolean {
    if (typeof aud === "string") {
        return aud === expectedAud;
    }
    if (Array.isArray(aud)) {
        return aud.some((entry) => typeof entry === "string" && entry === expectedAud);
    }
    return false;
}

interface CachedJwks {
    keys: readonly JsonWebKey[];
    fetchedAtMs: number;
}

export interface RsaJwksResolverOptions {
    ttlMs: number;
    minRefreshIntervalMs: number;
    failCooldownMs?: number;
    userAgent: string;
    timeoutMs?: number;
}

export interface RsaJwksResolver {
    resolveKey(
        jwksUrl: string,
        kid: string,
        nowMs: number,
        fetchImpl: HttpFetchLike,
    ): Promise<JsonWebKey | null>;
    resetForTest(): void;
}

function extractRsaJwks(raw: unknown): JsonWebKey[] | null {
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
}

/**
 * Creates a Workers-safe isolate-level RSA JWKS cache/resolver.
 * Stores ONLY resolved plain `JsonWebKey[]` snapshots (never in-flight fetch Promises),
 * enforces an `AbortController` timeout, and cancels unread bodies on non-2xx responses.
 */
export function createRsaJwksResolver(options: RsaJwksResolverOptions): RsaJwksResolver {
    const cache = new Map<string, CachedJwks>();
    const failCooldown = new Map<string, number>();
    const timeoutMs = options.timeoutMs ?? DEFAULT_JWKS_TIMEOUT_MS;

    return {
        async resolveKey(jwksUrl, kid, nowMs, fetchImpl) {
            const cached = cache.get(jwksUrl);
            if (cached && nowMs - cached.fetchedAtMs < options.ttlMs) {
                const match = cached.keys.find((key) => Reflect.get(key, "kid") === kid);
                if (match) {
                    return match;
                }
                if (nowMs - cached.fetchedAtMs < options.minRefreshIntervalMs) {
                    return null;
                }
            }

            if (options.failCooldownMs && options.failCooldownMs > 0) {
                const lastFailMs = failCooldown.get(jwksUrl);
                if (lastFailMs !== undefined && nowMs - lastFailMs < options.failCooldownMs) {
                    return null;
                }
            }

            let freshKeys: JsonWebKey[] | null = null;
            try {
                const res = await fetchJsonWithTimeout(
                    fetchImpl,
                    jwksUrl,
                    {
                        method: "GET",
                        headers: {
                            Accept: "application/json",
                            "User-Agent": options.userAgent,
                        },
                    },
                    timeoutMs,
                );
                if (res.ok) {
                    freshKeys = extractRsaJwks(res.data);
                }
            } catch {
                freshKeys = null;
            }

            if (!freshKeys) {
                if (options.failCooldownMs && options.failCooldownMs > 0) {
                    setBoundedMapEntry(failCooldown, jwksUrl, nowMs, MAX_JWKS_CACHE_ENTRIES);
                }
                return null;
            }

            failCooldown.delete(jwksUrl);
            setBoundedMapEntry(
                cache,
                jwksUrl,
                { keys: freshKeys, fetchedAtMs: nowMs },
                MAX_JWKS_CACHE_ENTRIES,
                {
                    nowMs,
                    getExpiresAt: (entry) => entry.fetchedAtMs + options.ttlMs,
                },
            );
            return freshKeys.find((key) => Reflect.get(key, "kid") === kid) ?? null;
        },

        resetForTest() {
            cache.clear();
            failCooldown.clear();
        },
    };
}

/**
 * Verifies an RS256 (`RSASSA-PKCS1-v1_5` + SHA-256) JWS signature using SubtleCrypto.
 */
export async function verifyRs256Signature(
    jwk: JsonWebKey,
    headerB64: string,
    payloadB64: string,
    signatureBytes: Uint8Array<ArrayBuffer>,
): Promise<{ ok: true } | { ok: false; reason: "invalid_signature" | "verify_error" }> {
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
        return valid ? { ok: true } : { ok: false, reason: "invalid_signature" };
    } catch {
        return { ok: false, reason: "verify_error" };
    }
}
