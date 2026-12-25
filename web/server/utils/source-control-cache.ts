import { eq, like, lte, or, sql } from "drizzle-orm";

import { sourceControlCache } from "../databases/default";
import { readAffectedRowsOrNull, resolveAppDatabase } from "./d1";
import type { VoicettDatabase } from "./d1";
import {
    edgeCacheRequest as buildScopedEdgeCacheRequest,
    getEdgeCache,
    scheduleWork,
    setBoundedMapEntry,
    touchLruMapEntry,
    writeEdgeJsonCache,
} from "./edge-cache";
import { isRecord } from "./env";
import type { EnvRecord } from "./env";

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
    useMemoryCache?: boolean;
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

function edgeCacheRequest(namespace: string, key: string): Request {
    return buildScopedEdgeCacheRequest(CACHE_NAMESPACE_PREFIX, namespace, key);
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
    setBoundedMapEntry(memoryCache, fullKey, entry, MAX_MEMORY_ENTRIES);
}

function setBoundedLease(fullKey: string, leaseUntilMs: number, nowMs: number): void {
    setBoundedMapEntry(revalidationLeaseCache, fullKey, leaseUntilMs, MAX_LEASE_ENTRIES, {
        nowMs,
        getExpiresAt: (until) => until,
    });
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

async function readD1Entry<T>(
    db: VoicettDatabase,
    fullKey: string,
): Promise<{ value: T; payloadJson: string; fetchedAtMs: number; expiresAtMs: number } | null> {
    try {
        const [row] = await db
            .select({
                payloadJson: sourceControlCache.payloadJson,
                fetchedAt: sourceControlCache.fetchedAt,
                expiresAt: sourceControlCache.expiresAt,
            })
            .from(sourceControlCache)
            .where(eq(sourceControlCache.cacheKey, fullKey))
            .limit(1);
        if (!row || typeof row.payloadJson !== "string") {
            return null;
        }
        const parsed = JSON.parse(row.payloadJson) as T;
        return {
            value: parsed,
            payloadJson: row.payloadJson,
            fetchedAtMs: Number(row.fetchedAt) * 1000,
            expiresAtMs: Number(row.expiresAt) * 1000,
        };
    } catch {
        // Gracefully degrade if D1 migration hasn't run yet or table is unavailable.
        return null;
    }
}

async function writeD1Entry(
    db: VoicettDatabase,
    fullKey: string,
    payloadJson: string,
    fetchedAtMs: number,
    expiresAtMs: number,
): Promise<void> {
    try {
        await db
            .insert(sourceControlCache)
            .values({
                cacheKey: fullKey,
                payloadJson,
                fetchedAt: Math.floor(fetchedAtMs / 1000),
                expiresAt: Math.floor(expiresAtMs / 1000),
            })
            .onConflictDoUpdate({
                target: sourceControlCache.cacheKey,
                set: {
                    payloadJson: sql`excluded.payload_json`,
                    fetchedAt: sql`excluded.fetched_at`,
                    expiresAt: sql`excluded.expires_at`,
                },
            });
    } catch {
        // Non-fatal: Memory and Edge cache continue functioning without D1 persistence.
    }
}

async function tryAcquireD1RevalidationLease(
    db: VoicettDatabase,
    fullKey: string,
    nowMs: number,
    leaseMs: number,
): Promise<boolean> {
    const leaseKey = `${D1_LEASE_PREFIX}${fullKey}`;
    const nowSec = Math.floor(nowMs / 1000);
    const leaseUntilSec = Math.ceil((nowMs + leaseMs) / 1000);
    try {
        const res = await db
            .insert(sourceControlCache)
            .values({
                cacheKey: leaseKey,
                payloadJson: "1",
                fetchedAt: nowSec,
                expiresAt: leaseUntilSec,
            })
            .onConflictDoUpdate({
                target: sourceControlCache.cacheKey,
                set: {
                    fetchedAt: sql`excluded.fetched_at`,
                    expiresAt: sql`excluded.expires_at`,
                },
                setWhere: lte(sourceControlCache.expiresAt, nowSec),
            });
        const affected = readAffectedRowsOrNull(res);
        if (affected !== null && affected === 0) {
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

    const db = options.env ? resolveAppDatabase(options.env) : null;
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
export async function readSwrCache<T>(
    options: ReadSwrCacheOptions,
): Promise<SwrCacheHit<T> | null> {
    const fullKey = compoundKey(options.namespace, options.key);

    const useMemoryCache = options.useMemoryCache !== false;
    if (useMemoryCache) {
        const mem = memoryCache.get(fullKey);
        if (mem) {
            const check = isUsable(mem, options.nowMs, options.staleGraceMs);
            if (check.usable) {
                // Maintain LRU recency on memory cache hit.
                touchLruMapEntry(memoryCache, fullKey, mem);
                return {
                    value: mem.value as T,
                    stale: check.stale,
                    layer: "memory",
                };
            }
            // Prune expired entry beyond staleGraceMs.
            memoryCache.delete(fullKey);
        }
    }

    const edgeCache = options.useEdgeCache !== false ? getEdgeCache() : null;
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(
                edgeCacheRequest(options.namespace, options.key),
            );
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
                        if (useMemoryCache) {
                            setMemoryEntry(fullKey, {
                                value: envelope.value,
                                fetchedAtMs: envelope.fetchedAtMs,
                                expiresAtMs: envelope.expiresAtMs,
                            });
                        }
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

    const db = options.env ? resolveAppDatabase(options.env) : null;
    if (db) {
        const d1Entry = await readD1Entry<T>(db, fullKey);
        if (d1Entry) {
            const check = isUsable(d1Entry, options.nowMs, options.staleGraceMs);
            if (check.usable) {
                if (useMemoryCache) {
                    setMemoryEntry(fullKey, {
                        value: d1Entry.value,
                        fetchedAtMs: d1Entry.fetchedAtMs,
                        expiresAtMs: d1Entry.expiresAtMs,
                    });
                }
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
                    writeEdgeJsonCache(
                        edgeCache,
                        edgeCacheRequest(options.namespace, options.key),
                        envelopeJson,
                        remainingMaxAgeSeconds,
                        options.waitUntil,
                    );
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
    const db = options.env ? resolveAppDatabase(options.env) : null;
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
        writeEdgeJsonCache(
            edgeCache,
            edgeCacheRequest(options.namespace, options.key),
            envelopeJson,
            maxAgeSeconds,
            options.waitUntil,
        );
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
                edgeCache.delete(edgeCacheRequest(options.namespace, key)).catch(() => false),
            );
        }
    }

    const db = options.env ? resolveAppDatabase(options.env) : null;
    if (db) {
        tasks.push(
            db
                .delete(sourceControlCache)
                .where(
                    or(
                        like(sourceControlCache.cacheKey, `${prefix}%`),
                        like(sourceControlCache.cacheKey, `${D1_LEASE_PREFIX}${prefix}%`),
                    ),
                )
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
