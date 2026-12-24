import { type EnvRecord, isRecord } from "./env";
import { type D1DatabaseLike, readD1Database } from "./uptime-monitor";

const DEFAULT_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";
const CACHE_NAMESPACE_PREFIX = "/__internal-cache/source-control-v3";
const MAX_MEMORY_ENTRIES = 64;
const MAX_LEASE_ENTRIES = 64;
const DEFAULT_REVALIDATION_LEASE_MS = 30_000;
const D1_LEASE_PREFIX = "__lease__:";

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

interface D1LeaseRow {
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
    waitUntil?: (promise: Promise<unknown>) => void;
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

export interface InvalidateSwrCacheOptions {
    namespace: string;
    keys?: readonly string[];
    env?: EnvRecord;
    useEdgeCache?: boolean;
    waitUntil?: (promise: Promise<unknown>) => void;
}

export interface ScheduleSwrRevalidationOptions {
    namespace: string;
    key: string;
    nowMs: number;
    leaseMs?: number;
    env?: EnvRecord;
    waitUntil?: (promise: Promise<unknown>) => void;
    task: () => Promise<unknown>;
}

const memoryCache = new Map<string, MemorySwrEntry>();
const revalidationLeaseCache = new Map<string, number>();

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

function buildEdgeEnvelopeJson(
    payloadJson: string,
    fetchedAtMs: number,
    expiresAtMs: number,
): string {
    const safeFetched = Number.isFinite(fetchedAtMs) ? Math.trunc(fetchedAtMs) : 0;
    const safeExpires = Number.isFinite(expiresAtMs) ? Math.trunc(expiresAtMs) : 0;
    return `{"value":${payloadJson},"fetchedAtMs":${safeFetched},"expiresAtMs":${safeExpires}}`;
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

function setBoundedLease(fullKey: string, leaseUntilMs: number, nowMs: number): void {
    revalidationLeaseCache.delete(fullKey);
    revalidationLeaseCache.set(fullKey, leaseUntilMs);
    if (revalidationLeaseCache.size <= MAX_LEASE_ENTRIES) {
        return;
    }
    for (const [k, until] of revalidationLeaseCache) {
        if (until <= nowMs) {
            revalidationLeaseCache.delete(k);
        }
    }
    while (revalidationLeaseCache.size > MAX_LEASE_ENTRIES) {
        const oldest = revalidationLeaseCache.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        revalidationLeaseCache.delete(oldest);
    }
}

function isUsable(
    entry: { fetchedAtMs: number; expiresAtMs: number },
    nowMs: number,
    staleGraceMs: number,
): {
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
): Promise<{ value: T; payloadJson: string; fetchedAtMs: number; expiresAtMs: number } | null> {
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
            payloadJson: row.payload_json,
            fetchedAtMs: Number(row.fetched_at) * 1000,
            expiresAtMs: Number(row.expires_at) * 1000,
        };
    } catch {
        // Gracefully degrade if D1 migration hasn't run yet or table is unavailable.
        return null;
    }
}

async function writeD1Entry(
    db: D1DatabaseLike,
    fullKey: string,
    payloadJson: string,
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
                payloadJson,
                Math.floor(fetchedAtMs / 1000),
                Math.floor(expiresAtMs / 1000),
            )
            .run();
    } catch {
        // Non-fatal: Memory and Edge cache continue functioning without D1 persistence.
    }
}

async function tryAcquireD1RevalidationLease(
    db: D1DatabaseLike,
    fullKey: string,
    nowMs: number,
    leaseMs: number,
): Promise<boolean> {
    const leaseKey = `${D1_LEASE_PREFIX}${fullKey}`;
    const nowSec = Math.floor(nowMs / 1000);
    const leaseUntilSec = Math.ceil((nowMs + leaseMs) / 1000);
    try {
        const existing = await db
            .prepare(
                `SELECT expires_at
                 FROM source_control_cache
                 WHERE cache_key = ?`,
            )
            .bind(leaseKey)
            .first<D1LeaseRow>();
        if (existing && Number(existing.expires_at) > nowSec) {
            return false;
        }
        const res = await db
            .prepare(
                `INSERT INTO source_control_cache (cache_key, payload_json, fetched_at, expires_at)
                 VALUES (?, '1', ?, ?)
                 ON CONFLICT(cache_key) DO UPDATE SET
                   fetched_at = excluded.fetched_at,
                   expires_at = excluded.expires_at
                 WHERE source_control_cache.expires_at <= ?`,
            )
            .bind(leaseKey, nowSec, leaseUntilSec, nowSec)
            .run();
        if (typeof res?.meta?.changes === "number" && res.meta.changes === 0) {
            return false;
        }
        return true;
    } catch {
        // Degrade gracefully when D1 table is unavailable or mocked without lease support.
        return true;
    }
}

/**
 * Coordinates SWR background revalidation with a lightweight in-isolate + D1 cooldown lease
 * to prevent duplicate revalidation stampedes across concurrent requests and isolates.
 */
export function scheduleSwrRevalidation(options: ScheduleSwrRevalidationOptions): boolean {
    const fullKey = compoundKey(options.namespace, options.key);
    const leaseMs = options.leaseMs ?? DEFAULT_REVALIDATION_LEASE_MS;
    const existingLease = revalidationLeaseCache.get(fullKey);
    if (existingLease !== undefined && existingLease > options.nowMs) {
        return false;
    }
    setBoundedLease(fullKey, options.nowMs + leaseMs, options.nowMs);

    const db = options.env ? readD1Database(options.env) : null;
    const work = (async () => {
        if (db) {
            const acquired = await tryAcquireD1RevalidationLease(
                db,
                fullKey,
                options.nowMs,
                leaseMs,
            );
            if (!acquired) {
                return;
            }
        }
        await options.task();
    })().catch(() => undefined);

    scheduleWork(work, options.waitUntil);
    return true;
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
            // Maintain LRU recency on memory cache hit.
            memoryCache.delete(fullKey);
            memoryCache.set(fullKey, mem);
            return {
                value: mem.value as T,
                stale: check.stale,
                layer: "memory",
            };
        }
        // Prune expired entry beyond staleGraceMs.
        memoryCache.delete(fullKey);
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
                setMemoryEntry(fullKey, {
                    value: d1Entry.value,
                    fetchedAtMs: d1Entry.fetchedAtMs,
                    expiresAtMs: d1Entry.expiresAtMs,
                });
                if (edgeCache && !check.stale) {
                    const remainingMaxAgeSeconds = Math.max(
                        60,
                        Math.floor(
                            (d1Entry.fetchedAtMs + options.staleGraceMs - options.nowMs) / 1000,
                        ),
                    );
                    const envelopeJson = buildEdgeEnvelopeJson(
                        d1Entry.payloadJson,
                        d1Entry.fetchedAtMs,
                        d1Entry.expiresAtMs,
                    );
                    const backfillWork = edgeCache
                        .put(
                            edgeCacheRequest(options.namespace, options.key),
                            new Response(envelopeJson, {
                                headers: {
                                    "Content-Type": "application/json",
                                    "Cache-Control": `public, max-age=${remainingMaxAgeSeconds}`,
                                },
                            }),
                        )
                        .catch(() => undefined);
                    scheduleWork(backfillWork, options.waitUntil);
                }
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
    revalidationLeaseCache.delete(fullKey);

    const edgeCache = options.useEdgeCache !== false ? getEdgeCache() : null;
    const db = options.env ? readD1Database(options.env) : null;
    if (!edgeCache && !db) {
        return;
    }

    // Serialize snapshot JSON once and reuse for both Edge Cache envelope and D1 row.
    const payloadJson = JSON.stringify(options.value) ?? "null";

    if (edgeCache) {
        const maxAgeSeconds = Math.max(
            60,
            Math.floor(Math.max(options.ttlMs, options.staleGraceMs) / 1000),
        );
        const envelopeJson = buildEdgeEnvelopeJson(payloadJson, options.nowMs, expiresAtMs);
        const edgeWork = edgeCache
            .put(
                edgeCacheRequest(options.namespace, options.key),
                new Response(envelopeJson, {
                    headers: {
                        "Content-Type": "application/json",
                        "Cache-Control": `public, max-age=${maxAgeSeconds}`,
                    },
                }),
            )
            .catch(() => undefined);
        scheduleWork(edgeWork, options.waitUntil);
    }

    if (db) {
        const d1Work = writeD1Entry(db, fullKey, payloadJson, options.nowMs, expiresAtMs);
        scheduleWork(d1Work, options.waitUntil);
    }
}

export function invalidateSwrMemoryCache(prefix?: string): void {
    if (!prefix) {
        memoryCache.clear();
        revalidationLeaseCache.clear();
        return;
    }
    for (const key of memoryCache.keys()) {
        if (key.startsWith(prefix)) {
            memoryCache.delete(key);
        }
    }
    for (const key of revalidationLeaseCache.keys()) {
        if (key.startsWith(prefix)) {
            revalidationLeaseCache.delete(key);
        }
    }
}

export async function invalidateSwrCache(options: InvalidateSwrCacheOptions): Promise<void> {
    const prefix = `${options.namespace}:`;
    invalidateSwrMemoryCache(prefix);

    const tasks: Array<Promise<unknown>> = [];
    const edgeCache = options.useEdgeCache !== false ? getEdgeCache() : null;
    if (edgeCache && options.keys && options.keys.length > 0) {
        for (const key of options.keys) {
            tasks.push(
                edgeCache
                    .delete(edgeCacheRequest(options.namespace, key))
                    .catch(() => false),
            );
        }
    }

    const db = options.env ? readD1Database(options.env) : null;
    if (db) {
        tasks.push(
            db
                .prepare(
                    `DELETE FROM source_control_cache
                     WHERE cache_key LIKE ? OR cache_key LIKE ?`,
                )
                .bind(`${prefix}%`, `${D1_LEASE_PREFIX}${prefix}%`)
                .run()
                .catch(() => undefined),
        );
    }

    if (tasks.length === 0) {
        return;
    }

    const work = Promise.allSettled(tasks).then(() => undefined);
    if (options.waitUntil) {
        options.waitUntil(work);
    }
    await work;
}

export function resetSourceControlTierCacheForTest(): void {
    memoryCache.clear();
    revalidationLeaseCache.clear();
}
