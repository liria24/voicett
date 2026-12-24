import { type EnvRecord, readEnvCsv, readEnvString } from "./env";
import { type FetchLike, fetchVoicettOwners } from "./voicett-client";

const OWNERS_CACHE_TTL_MS = 60_000;
const OWNER_COOKIE_TTL_SECONDS = 600;
const DEFAULT_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";

interface CachedOwners {
    ids: ReadonlySet<string>;
    fetchedAt: number;
    synced: boolean;
}

interface EdgeOwnersPayload {
    ids: string[];
    fetchedAt: number;
    synced: boolean;
}

interface WorkerCacheStorage {
    default?: Cache;
}

let cachedOwners: CachedOwners | null = null;
const hmacKeyCache = new Map<string, CryptoKey>();

function getEdgeCache(): Cache | null {
    if (typeof caches === "undefined") {
        return null;
    }
    const storage = caches as unknown as WorkerCacheStorage;
    return storage.default ?? null;
}

function edgeOwnersCacheRequest(baseUrl: string): Request {
    return new Request(
        `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/owners-v1/${encodeURIComponent(baseUrl || "default")}`,
    );
}

export function resetOwnerCacheForTest(): void {
    cachedOwners = null;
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

async function getHmacKey(secret: string): Promise<CryptoKey> {
    const existing = hmacKeyCache.get(secret);
    if (existing) {
        return existing;
    }
    const key = await crypto.subtle.importKey(
        "raw",
        new TextEncoder().encode(secret),
        { name: "HMAC", hash: "SHA-256" },
        false,
        ["sign"],
    );
    hmacKeyCache.set(secret, key);
    return key;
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
 * 1. Per-isolate resolved-value memory cache (60s)
 * 2. Cloudflare Edge Cache (`caches.default`, 60s) so cold isolates share owner lookups per PoP
 * 3. Dynamically queries voicett's OIDC-protected GET /v1/admin/owners (Discord Application Owner +
 *    accepted Team Owners/Admins from internal/authz).
 *    (Never shares in-flight fetch Promises across requests to respect Cloudflare Workers I/O isolation.)
 * 4. Falls back to the last cached set and optional OWNER_USER_IDS env var ONLY when voicett is
 *    unreachable, allowing owners to inspect outage/Railway status even while the bot is down.
 */
export async function resolveBotOwnerIds(
    env: EnvRecord,
    options?: {
        nowMs?: number;
        fetchImpl?: FetchLike;
        forceRefresh?: boolean;
        waitUntil?: (promise: Promise<unknown>) => void;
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

    const baseUrl = readEnvString(env, "VOICETT_API_BASE_URL") ?? "";
    const edgeCache = options?.fetchImpl ? null : getEdgeCache();

    if (!options?.forceRefresh && edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeOwnersCacheRequest(baseUrl));
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as Partial<EdgeOwnersPayload>;
                if (
                    Array.isArray(parsed.ids) &&
                    typeof parsed.fetchedAt === "number" &&
                    nowMs - parsed.fetchedAt < OWNERS_CACHE_TTL_MS
                ) {
                    const merged = new Set<string>(fallbackIds);
                    for (const id of parsed.ids) {
                        if (typeof id === "string" && id.trim().length > 0) {
                            merged.add(id.trim());
                        }
                    }
                    cachedOwners = {
                        ids: merged,
                        fetchedAt: parsed.fetchedAt,
                        synced: parsed.synced === true,
                    };
                    return { ids: merged, source: "cache" };
                }
            }
        } catch {
            // Fall through to live voicett lookup on edge cache errors.
        }
    }

    try {
        const remote = await fetchVoicettOwners(env, options?.fetchImpl);
        const remoteIds: string[] = [];
        const merged = new Set<string>();
        for (const id of remote.owner_ids) {
            const trimmed = id.trim();
            if (trimmed.length > 0) {
                remoteIds.push(trimmed);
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
        if (edgeCache) {
            const edgePayload: EdgeOwnersPayload = {
                ids: remoteIds,
                fetchedAt: nowMs,
                synced: remote.synced,
            };
            const putWork = edgeCache
                .put(
                    edgeOwnersCacheRequest(baseUrl),
                    new Response(JSON.stringify(edgePayload), {
                        headers: {
                            "Content-Type": "application/json",
                            "Cache-Control": `public, max-age=${Math.floor(OWNERS_CACHE_TTL_MS / 1000)}`,
                        },
                    }),
                )
                .catch(() => undefined);
            if (options?.waitUntil) {
                options.waitUntil(putWork);
            } else {
                void putWork;
            }
        }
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
}

export async function isBotOwner(
    env: EnvRecord,
    discordUserId: string,
    options?: {
        nowMs?: number;
        fetchImpl?: FetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<boolean> {
    const target = discordUserId.trim();
    if (target.length === 0) {
        return false;
    }
    const { ids } = await resolveBotOwnerIds(env, options);
    return ids.has(target);
}

export function extractUserDiscordId(user: Record<string, unknown>): string {
    const direct = user.discordId;
    if (typeof direct === "string" && direct.trim().length > 0) {
        return direct.trim();
    }
    const email = typeof user.email === "string" ? user.email : "";
    const match = /^(\d{17,22})@users\.discord\.invalid$/i.exec(email);
    return match?.[1] ?? "";
}

export class OwnerForbiddenError extends Error {
    constructor(message = "Bot owner permissions could not be verified.") {
        super(message);
        this.name = "OwnerForbiddenError";
    }
}
