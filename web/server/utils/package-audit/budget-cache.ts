import {
    edgeCacheRequest,
    setBoundedMapEntry,
    touchLruMapEntry,
    writeEdgeJsonCache,
} from "../edge-cache";
import { isRecord } from "../env";
import { invalidateSwrMemoryCache } from "../source-control-cache";
import { SOURCE_CONTROL_CACHE_PREFIX } from "../source-control/config";

export const MAX_REGISTRY_LOOKUPS = 80;
export const MAX_PACKAGE_AUDIT_SUBREQUESTS = 200;
export const MAX_OSV_DETAIL_FETCHES = 30;
export const OSV_DETAIL_CACHE_TTL_MS = 24 * 60 * 60 * 1000; // 24 hours
export const REGISTRY_ITEM_CACHE_TTL_MS = 6 * 60 * 60 * 1000; // 6 hours per-package cache
export const REGISTRY_NEGATIVE_CACHE_TTL_MS = 60 * 60 * 1000; // 1 hour negative cache for 404/unpublished
export const MAX_OSV_DETAIL_CACHE_ENTRIES = 128;
export const MAX_REGISTRY_MEMORY_ENTRIES = 512;
export const SWR_WRITE_SUBREQUEST_RESERVE = 2;

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

export interface RegistryLookupResult {
    latestVersion: string | null;
    error?: string;
    negativeCacheable?: boolean;
    budgetExhausted?: boolean;
}

/**
 * Tracks combined external fetch + Cloudflare Cache API subrequests per invocation so
 * cold package audits always stay safely below Workers runtime subrequest caps.
 */
export class SubrequestBudget {
    private used = 0;
    readonly limit: number;

    constructor(limit: number) {
        this.limit = Math.max(0, Math.trunc(limit));
    }

    get consumed(): number {
        return this.used;
    }

    get remaining(): number {
        return Math.max(0, this.limit - this.used);
    }

    tryConsume(count = 1, reserve = 0): boolean {
        if (count <= 0) {
            return true;
        }
        if (this.used + count + reserve > this.limit) {
            return false;
        }
        this.used += count;
        return true;
    }

    refund(count = 1): void {
        if (count <= 0) {
            return;
        }
        this.used = Math.max(0, this.used - count);
    }
}

const osvDetailMemoryCache = new Map<string, MemoryCacheEntry<Record<string, unknown>>>();
const registryItemMemoryCache = new Map<string, MemoryCacheEntry<RegistryLookupResult>>();

function packageEdgeRequest(namespace: string, cacheKey: string): Request {
    return edgeCacheRequest(SOURCE_CONTROL_CACHE_PREFIX, namespace, cacheKey);
}

export function readOsvDetailMemory(vulnId: string, nowMs: number): Record<string, unknown> | null {
    const mem = osvDetailMemoryCache.get(vulnId);
    if (!mem) {
        return null;
    }
    if (mem.expiresAt > nowMs) {
        touchLruMapEntry(osvDetailMemoryCache, vulnId, mem);
        return mem.value;
    }
    osvDetailMemoryCache.delete(vulnId);
    return null;
}

export async function readOsvDetailCache(
    vulnId: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<Record<string, unknown> | null> {
    const memHit = readOsvDetailMemory(vulnId, nowMs);
    if (memHit) {
        return memHit;
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(packageEdgeRequest("osv-vuln", vulnId));
            if (cachedRes) {
                const raw: unknown = await cachedRes.json();
                if (
                    isRecord(raw) &&
                    "value" in raw &&
                    isRecord(raw.value) &&
                    typeof raw.expiresAt === "number"
                ) {
                    if (raw.expiresAt > nowMs) {
                        setBoundedMapEntry(
                            osvDetailMemoryCache,
                            vulnId,
                            { value: raw.value, expiresAt: raw.expiresAt },
                            MAX_OSV_DETAIL_CACHE_ENTRIES,
                            { nowMs, getExpiresAt: (v) => v.expiresAt },
                        );
                        return raw.value;
                    }
                    return null;
                }
                // Backward compatibility with legacy un-enveloped Edge Cache entries.
                if (isRecord(raw)) {
                    setBoundedMapEntry(
                        osvDetailMemoryCache,
                        vulnId,
                        { value: raw, expiresAt: nowMs + OSV_DETAIL_CACHE_TTL_MS },
                        MAX_OSV_DETAIL_CACHE_ENTRIES,
                        { nowMs, getExpiresAt: (v) => v.expiresAt },
                    );
                    return raw;
                }
            }
        } catch {
            // Fall through to live OSV detail lookup.
        }
    }
    return null;
}

export function writeOsvDetailCache(
    vulnId: string,
    edgeCache: Cache | null,
    value: Record<string, unknown>,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
    budget?: SubrequestBudget,
): void {
    const expiresAt = nowMs + OSV_DETAIL_CACHE_TTL_MS;
    setBoundedMapEntry(
        osvDetailMemoryCache,
        vulnId,
        { value, expiresAt },
        MAX_OSV_DETAIL_CACHE_ENTRIES,
        { nowMs, getExpiresAt: (v) => v.expiresAt },
    );
    if (edgeCache && (!budget || budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE))) {
        writeEdgeJsonCache(
            edgeCache,
            packageEdgeRequest("osv-vuln", vulnId),
            { value, expiresAt },
            Math.floor(OSV_DETAIL_CACHE_TTL_MS / 1000),
            waitUntilFn,
        );
    }
}

export function readRegistryItemMemory(key: string, nowMs: number): RegistryLookupResult | null {
    const mem = registryItemMemoryCache.get(key);
    if (!mem) {
        return null;
    }
    if (mem.expiresAt > nowMs) {
        touchLruMapEntry(registryItemMemoryCache, key, mem);
        return mem.value;
    }
    registryItemMemoryCache.delete(key);
    return null;
}

export async function readRegistryItemCache(
    key: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<RegistryLookupResult | null> {
    const memHit = readRegistryItemMemory(key, nowMs);
    if (memHit) {
        return memHit;
    }
    if (edgeCache) {
        try {
            const res = await edgeCache.match(packageEdgeRequest("registry-latest", key));
            if (res) {
                const raw: unknown = await res.json();
                if (
                    isRecord(raw) &&
                    "value" in raw &&
                    isRecord(raw.value) &&
                    typeof raw.expiresAt === "number" &&
                    (typeof raw.value.latestVersion === "string" ||
                        raw.value.latestVersion === null)
                ) {
                    if (raw.expiresAt <= nowMs) {
                        return null;
                    }
                    const value: RegistryLookupResult = {
                        latestVersion: raw.value.latestVersion,
                        error: typeof raw.value.error === "string" ? raw.value.error : undefined,
                    };
                    setBoundedMapEntry(
                        registryItemMemoryCache,
                        key,
                        { value, expiresAt: raw.expiresAt },
                        MAX_REGISTRY_MEMORY_ENTRIES,
                        { nowMs, getExpiresAt: (v) => v.expiresAt },
                    );
                    return value;
                }
                // Backward compatibility with legacy un-enveloped Edge Cache entries.
                if (
                    isRecord(raw) &&
                    (typeof raw.latestVersion === "string" || raw.latestVersion === null)
                ) {
                    const value: RegistryLookupResult = {
                        latestVersion: raw.latestVersion,
                        error: typeof raw.error === "string" ? raw.error : undefined,
                    };
                    setBoundedMapEntry(
                        registryItemMemoryCache,
                        key,
                        { value, expiresAt: nowMs + REGISTRY_ITEM_CACHE_TTL_MS },
                        MAX_REGISTRY_MEMORY_ENTRIES,
                        { nowMs, getExpiresAt: (v) => v.expiresAt },
                    );
                    return value;
                }
            }
        } catch {
            // Fall through to live lookup.
        }
    }
    return null;
}

export function writeRegistryItemCache(
    key: string,
    edgeCache: Cache | null,
    value: RegistryLookupResult,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
    budget?: SubrequestBudget,
): void {
    const ttlMs = value.latestVersion
        ? REGISTRY_ITEM_CACHE_TTL_MS
        : value.negativeCacheable
          ? REGISTRY_NEGATIVE_CACHE_TTL_MS
          : 0;
    if (ttlMs <= 0) {
        return;
    }

    const stored: RegistryLookupResult = {
        latestVersion: value.latestVersion,
        ...(value.error ? { error: value.error } : {}),
    };
    const expiresAt = nowMs + ttlMs;
    setBoundedMapEntry(
        registryItemMemoryCache,
        key,
        { value: stored, expiresAt },
        MAX_REGISTRY_MEMORY_ENTRIES,
        { nowMs, getExpiresAt: (v) => v.expiresAt },
    );
    if (edgeCache && (!budget || budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE))) {
        writeEdgeJsonCache(
            edgeCache,
            packageEdgeRequest("registry-latest", key),
            { value: stored, expiresAt },
            Math.max(60, Math.floor(ttlMs / 1000)),
            waitUntilFn,
        );
    }
}

export function getPackageAuditMemoryCacheSizesForTest(): {
    osvDetails: number;
    registryItems: number;
} {
    return {
        osvDetails: osvDetailMemoryCache.size,
        registryItems: registryItemMemoryCache.size,
    };
}

export function resetPackageAuditCacheForTest(): void {
    osvDetailMemoryCache.clear();
    registryItemMemoryCache.clear();
    invalidateSwrMemoryCache("packages:");
}

export async function runWithConcurrency<T, R>(
    items: readonly T[],
    concurrency: number,
    worker: (item: T) => Promise<R>,
): Promise<R[]> {
    const results: R[] = Array.from({ length: items.length });
    let cursor = 0;
    const runners = Array.from({ length: Math.min(concurrency, items.length) }, async () => {
        while (cursor < items.length) {
            const index = cursor++;
            results[index] = await worker(items[index]!);
        }
    });
    await Promise.all(runners);
    return results;
}
