import { DEFAULT_EDGE_CACHE_ORIGIN, getEdgeCache, writeEdgeJsonCache } from "./edge-cache";
import { readEnvCsv, readEnvString } from "./env";
import type { EnvRecord } from "./env";
import type { FetchLike } from "./http-client";
import { fetchVoicettOwners } from "./voicett-client";

const OWNERS_CACHE_TTL_MS = 60_000;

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

let cachedOwners: CachedOwners | null = null;

function edgeOwnersCacheRequest(baseUrl: string): Request {
    return new Request(
        `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/owners-v1/${encodeURIComponent(baseUrl || "default")}`,
    );
}

export function resetOwnerCacheForTest(): void {
    cachedOwners = null;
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
                const raw: unknown = await cachedRes.json();
                const parsed = raw as Partial<EdgeOwnersPayload>;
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
            writeEdgeJsonCache(
                edgeCache,
                edgeOwnersCacheRequest(baseUrl),
                edgePayload,
                Math.floor(OWNERS_CACHE_TTL_MS / 1000),
                options?.waitUntil,
            );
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
        forceRefresh?: boolean;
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
