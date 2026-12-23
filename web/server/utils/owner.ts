import { type EnvRecord, readEnvCsv } from "./env";
import { type FetchLike, fetchVoicettOwners } from "./voicett-client";

const OWNERS_CACHE_TTL_MS = 60_000;
const OWNER_COOKIE_TTL_SECONDS = 600;

interface CachedOwners {
    ids: ReadonlySet<string>;
    fetchedAt: number;
    synced: boolean;
}

let cachedOwners: CachedOwners | null = null;
let inFlightOwners: Promise<{
    ids: ReadonlySet<string>;
    source: "voicett" | "cache" | "fallback";
}> | null = null;

const hmacKeyCache = new Map<string, Promise<CryptoKey>>();

export function resetOwnerCacheForTest(): void {
    cachedOwners = null;
    inFlightOwners = null;
    hmacKeyCache.clear();
}

function bytesToBase64Url(bytes: Uint8Array): string {
    let binary = "";
    for (const b of bytes) {
        binary += String.fromCharCode(b);
    }
    return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

function constantTimeEqual(a: string, b: string): boolean {
    if (a.length !== b.length) {
        return false;
    }
    let diff = 0;
    for (let i = 0; i < a.length; i++) {
        diff |= a.charCodeAt(i) ^ b.charCodeAt(i);
    }
    return diff === 0;
}

function getHmacKey(secret: string): Promise<CryptoKey> {
    const existing = hmacKeyCache.get(secret);
    if (existing) {
        return existing;
    }
    const promise = crypto.subtle.importKey(
        "raw",
        new TextEncoder().encode(secret),
        { name: "HMAC", hash: "SHA-256" },
        false,
        ["sign"],
    );
    hmacKeyCache.set(secret, promise);
    return promise;
}

async function signPayload(secret: string, payload: string): Promise<string> {
    const key = await getHmacKey(secret);
    const sig = await crypto.subtle.sign("HMAC", key, new TextEncoder().encode(payload));
    return bytesToBase64Url(new Uint8Array(sig));
}

export async function createOwnerCookieValue(
    secret: string,
    userId: string,
    discordId: string,
    nowMs = Date.now(),
): Promise<string> {
    const expSec = Math.floor(nowMs / 1000) + OWNER_COOKIE_TTL_SECONDS;
    const payload = `${encodeURIComponent(userId)}.${encodeURIComponent(discordId)}.${expSec}`;
    const sig = await signPayload(secret, payload);
    return `${payload}.${sig}`;
}

export async function verifyOwnerCookieValue(
    secret: string,
    cookieValue: string,
    expectedUserId: string,
    nowMs = Date.now(),
): Promise<string | null> {
    const parts = cookieValue.split(".");
    if (parts.length !== 4) {
        return null;
    }
    const [encUid, encDid, expStr, sig] = parts;
    if (!encUid || !encDid || !expStr || !sig) {
        return null;
    }
    const expSec = Number(expStr);
    if (!Number.isInteger(expSec) || expSec <= Math.floor(nowMs / 1000)) {
        return null;
    }
    const payload = `${encUid}.${encDid}.${expStr}`;
    const expectedSig = await signPayload(secret, payload);
    if (!constantTimeEqual(sig, expectedSig)) {
        return null;
    }
    let uid: string;
    let did: string;
    try {
        uid = decodeURIComponent(encUid);
        did = decodeURIComponent(encDid);
    } catch {
        return null;
    }
    if (uid !== expectedUserId || did.length === 0) {
        return null;
    }
    return did;
}

/**
 * Resolves the authoritative set of Discord Bot owner snowflake IDs:
 * 1. Dynamically queries voicett's OIDC-protected GET /v1/admin/owners (Discord Application Owner +
 *    accepted Team Owners/Admins from internal/authz) with a 60s in-memory cache and in-flight
 *    request coalescing.
 * 2. Falls back to the last cached set and optional OWNER_USER_IDS env var ONLY when voicett is
 *    unreachable, allowing owners to inspect outage/Railway status even while the bot is down.
 */
export async function resolveBotOwnerIds(
    env: EnvRecord,
    options?: {
        nowMs?: number;
        fetchImpl?: FetchLike;
        forceRefresh?: boolean;
    },
): Promise<{ ids: ReadonlySet<string>; source: "voicett" | "cache" | "fallback" }> {
    const nowMs = options?.nowMs ?? Date.now();
    const fallbackIds = readEnvCsv(env, "OWNER_USER_IDS");

    if (
        !options?.forceRefresh &&
        cachedOwners !== null &&
        nowMs - cachedOwners.fetchedAt < OWNERS_CACHE_TTL_MS
    ) {
        return { ids: cachedOwners.ids, source: "cache" };
    }

    if (!options?.forceRefresh && !options?.fetchImpl && inFlightOwners) {
        return inFlightOwners;
    }

    const work = (async (): Promise<{
        ids: ReadonlySet<string>;
        source: "voicett" | "cache" | "fallback";
    }> => {
        try {
            const remote = await fetchVoicettOwners(env, options?.fetchImpl);
            const merged = new Set<string>();
            for (const id of remote.owner_ids) {
                const trimmed = id.trim();
                if (trimmed.length > 0) {
                    merged.add(trimmed);
                }
            }
            for (const id of fallbackIds) {
                merged.add(id);
            }
            cachedOwners = {
                ids: merged,
                fetchedAt: nowMs,
                synced: remote.synced,
            };
            return { ids: merged, source: "voicett" };
        } catch {
            const merged = new Set<string>(fallbackIds);
            if (cachedOwners !== null) {
                for (const id of cachedOwners.ids) {
                    merged.add(id);
                }
            }
            return { ids: merged, source: "fallback" };
        }
    })();

    if (!options?.fetchImpl) {
        inFlightOwners = work;
        void work.finally(() => {
            if (inFlightOwners === work) {
                inFlightOwners = null;
            }
        });
    }

    return work;
}

export async function isBotOwner(
    env: EnvRecord,
    discordUserId: string,
    options?: {
        nowMs?: number;
        fetchImpl?: FetchLike;
    },
): Promise<boolean> {
    const target = discordUserId.trim();
    if (target.length === 0) {
        return false;
    }
    const { ids } = await resolveBotOwnerIds(env, options);
    return ids.has(target);
}

export class OwnerForbiddenError extends Error {
    constructor(message = "Bot owner permissions could not be verified.") {
        super(message);
        this.name = "OwnerForbiddenError";
    }
}
