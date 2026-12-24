import { type EnvRecord, isRecord } from "./env";
import { type D1DatabaseLike, readD1Database } from "./uptime-monitor";

const DEFAULT_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";
const CACHE_NAMESPACE_PREFIX = "/__internal-cache/source-control-v3";
const MAX_MEMORY_ENTRIES = 64;

interface MemorySwrEntry {
    value: unknown;
    fetchedAtMs: number;
    expiresAtMs: number;
}

interface EdgeEnvelope<T> {
    value: T;
    fetchedAtMs: number;
    expiresAtMs: number;
}

interface D1CacheRow {
    payload_json: string;
    fetched_at: number;
    expires_at: number;
}

interface WorkerCacheStorage {
    default?: Cache;
}

export interface SwrCacheHit<T> {
    value: T;
    stale: boolean;
    layer: "memory" | "edge" | "d1";
}

export interface ReadSwrCacheOptions {
    namespace: string;
    key: string;
    nowMs: number;
    staleGraceMs: number;
    env?: EnvRecord;
    useEdgeCache?: boolean;
}

export interface WriteSwrCacheOptions<T> {
    namespace: string;
    key: string;
    value: T;
    nowMs: number;
    ttlMs: number;
    staleGraceMs: number;
    env?: EnvRecord;
    useEdgeCache?: boolean;
    waitUntil?: (promise: Promise<unknown>) => void;
}

const memoryCache = new Map<string, MemorySwrEntry>();

function compoundKey(namespace: string, key: string): string {
    return `${namespace}:${key}`;
}

function getEdgeCache(): Cache | null {
    if (typeof caches === "undefined") {
        return null;
    }
    const storage = caches as unknown as WorkerCacheStorage;
    return storage.default ?? null;
}

function edgeCacheRequest(namespace: string, key: string): Request {
    return new Request(
        `${DEFAULT_EDGE_CACHE_ORIGIN}${CACHE_NAMESPACE_PREFIX}/${encodeURIComponent(namespace)}/${encodeURIComponent(key)}`,
    );
}

function setMemoryEntry(fullKey: string, entry: MemorySwrEntry): void {
    memoryCache.delete(fullKey);
    memoryCache.set(fullKey, entry);
    while (memoryCache.size > MAX_MEMORY_ENTRIES) {
        const oldest = memoryCache.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        memoryCache.delete(oldest);
    }
}

function isUsable(entry: { fetchedAtMs: number; expiresAtMs: number }, nowMs: number, staleGraceMs: number): {
    usable: boolean;
    stale: boolean;
} {
    if (entry.expiresAtMs > nowMs) {
        return { usable: true, stale: false };
    }
    if (entry.fetchedAtMs + staleGraceMs > nowMs) {
        return { usable: true, stale: true };
    }
    return { usable: false, stale: true };
}

function scheduleWork(
    work: Promise<unknown>,
    waitUntil?: (promise: Promise<unknown>) => void,
): void {
    if (waitUntil) {
        waitUntil(work);
    } else {
        void work;
    }
}

async function readD1Entry<T>(
    db: D1DatabaseLike,
    fullKey: string,
): Promise<{ value: T; fetchedAtMs: number; expiresAtMs: number } | null> {
    try {
        const row = await db
            .prepare(
                `SELECT payload_json, fetched_at, expires_at
                 FROM source_control_cache
                 WHERE cache_key = ?`,
            )
            .bind(fullKey)
            .first<D1CacheRow>();
        if (!row || typeof row.payload_json !== "string") {
            return null;
        }
        const parsed = JSON.parse(row.payload_json) as T;
        return {
            value: parsed,
            fetchedAtMs: Number(row.fetched_at) * 1000,
            expiresAtMs: Number(row.expires_at) * 1000,
        };
    } catch {
        // Gracefully degrade if D1 migration hasn't run yet or table is unavailable.
        return null;
    }
}

async function writeD1Entry<T>(
    db: D1DatabaseLike,
    fullKey: string,
    value: T,
    fetchedAtMs: number,
    expiresAtMs: number,
): Promise<void> {
    try {
        await db
            .prepare(
                `INSERT INTO source_control_cache (cache_key, payload_json, fetched_at, expires_at)
                 VALUES (?, ?, ?, ?)
                 ON CONFLICT(cache_key) DO UPDATE SET
                   payload_json = excluded.payload_json,
                   fetched_at = excluded.fetched_at,
                   expires_at = excluded.expires_at`,
            )
            .bind(
                fullKey,
                JSON.stringify(value),
                Math.floor(fetchedAtMs / 1000),
                Math.floor(expiresAtMs / 1000),
            )
            .run();
    } catch {
        // Non-fatal: Memory and Edge cache continue functioning without D1 persistence.
    }
}

/**
 * Reads from the 3-tier SWR cache: Isolate Memory -> Cloudflare Edge Cache -> Cloudflare D1.
 * Returns fresh entries immediately, or stale entries within `staleGraceMs` so callers can
 * serve instant responses and trigger background revalidation via `waitUntil`.
 */
export async function readSwrCache<T>(options: ReadSwrCacheOptions): Promise<SwrCacheHit<T> | null> {
    const fullKey = compoundKey(options.namespace, options.key);

    const mem = memoryCache.get(fullKey);
    if (mem) {
        const check = isUsable(mem, options.nowMs, options.staleGraceMs);
        if (check.usable) {
            return {
                value: mem.value as T,
                stale: check.stale,
                layer: "memory",
            };
        }
    }

    const edgeCache = options.useEdgeCache !== false ? getEdgeCache() : null;
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeCacheRequest(options.namespace, options.key));
            if (cachedRes) {
                const raw: unknown = await cachedRes.json();
                if (
                    isRecord(raw) &&
                    "value" in raw &&
                    typeof raw.fetchedAtMs === "number" &&
                    typeof raw.expiresAtMs === "number"
                ) {
                    const envelope = raw as unknown as EdgeEnvelope<T>;
                    const check = isUsable(envelope, options.nowMs, options.staleGraceMs);
                    if (check.usable) {
                        setMemoryEntry(fullKey, {
                            value: envelope.value,
                            fetchedAtMs: envelope.fetchedAtMs,
                            expiresAtMs: envelope.expiresAtMs,
                        });
                        return {
                            value: envelope.value,
                            stale: check.stale,
                            layer: "edge",
                        };
                    }
                }
            }
        } catch {
            // Fall through to D1 on edge cache errors.
        }
    }

    const db = options.env ? readD1Database(options.env) : null;
    if (db) {
        const d1Entry = await readD1Entry<T>(db, fullKey);
        if (d1Entry) {
            const check = isUsable(d1Entry, options.nowMs, options.staleGraceMs);
            if (check.usable) {
                setMemoryEntry(fullKey, d1Entry);
                return {
                    value: d1Entry.value,
                    stale: check.stale,
                    layer: "d1",
                };
            }
        }
    }

    return null;
}

export function writeSwrCache<T>(options: WriteSwrCacheOptions<T>): void {
    const fullKey = compoundKey(options.namespace, options.key);
    const expiresAtMs = options.nowMs + options.ttlMs;

    setMemoryEntry(fullKey, {
        value: options.value,
        fetchedAtMs: options.nowMs,
        expiresAtMs,
    });

    const edgeCache = options.useEdgeCache !== false ? getEdgeCache() : null;
    if (edgeCache) {
        const maxAgeSeconds = Math.max(
            60,
            Math.floor(Math.max(options.ttlMs, options.staleGraceMs) / 1000),
        );
        const envelope: EdgeEnvelope<T> = {
            value: options.value,
            fetchedAtMs: options.nowMs,
            expiresAtMs,
        };
        const edgeWork = edgeCache
            .put(
                edgeCacheRequest(options.namespace, options.key),
                new Response(JSON.stringify(envelope), {
                    headers: {
                        "Content-Type": "application/json",
                        "Cache-Control": `public, max-age=${maxAgeSeconds}`,
                    },
                }),
            )
            .catch(() => undefined);
        scheduleWork(edgeWork, options.waitUntil);
    }

    const db = options.env ? readD1Database(options.env) : null;
    if (db) {
        const d1Work = writeD1Entry(db, fullKey, options.value, options.nowMs, expiresAtMs);
        scheduleWork(d1Work, options.waitUntil);
    }
}

export function invalidateSwrMemoryCache(prefix?: string): void {
    if (!prefix) {
        memoryCache.clear();
        return;
    }
    for (const key of memoryCache.keys()) {
        if (key.startsWith(prefix)) {
            memoryCache.delete(key);
        }
    }
}

export function resetSourceControlTierCacheForTest(): void {
    memoryCache.clear();
}
