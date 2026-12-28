import { createTwoTierCache } from "../edge-cache";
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

function isStoredRegistryResult(value: unknown): value is RegistryLookupResult {
    return (
        isRecord(value) &&
        (typeof value.latestVersion === "string" || value.latestVersion === null) &&
        (value.error === undefined || typeof value.error === "string")
    );
}

const osvDetailCache = createTwoTierCache<Record<string, unknown>>({
    prefix: SOURCE_CONTROL_CACHE_PREFIX,
    namespace: "osv-vuln",
    maxEntries: MAX_OSV_DETAIL_CACHE_ENTRIES,
    validateValue: isRecord,
    parseLegacy: (raw, nowMs) =>
        isRecord(raw) ? { value: raw, expiresAt: nowMs + OSV_DETAIL_CACHE_TTL_MS } : null,
});

const registryItemCache = createTwoTierCache<RegistryLookupResult>({
    prefix: SOURCE_CONTROL_CACHE_PREFIX,
    namespace: "registry-latest",
    maxEntries: MAX_REGISTRY_MEMORY_ENTRIES,
    validateValue: isStoredRegistryResult,
    parseLegacy: (raw, nowMs) =>
        isStoredRegistryResult(raw)
            ? {
                  value: {
                      latestVersion: raw.latestVersion,
                      ...(typeof raw.error === "string" ? { error: raw.error } : {}),
                  },
                  expiresAt: nowMs + REGISTRY_ITEM_CACHE_TTL_MS,
              }
            : null,
});

export function readOsvDetailMemory(vulnId: string, nowMs: number): Record<string, unknown> | null {
    return osvDetailCache.readMemory(vulnId, nowMs);
}

export async function readOsvDetailCache(
    vulnId: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<Record<string, unknown> | null> {
    return osvDetailCache.read(edgeCache, vulnId, nowMs);
}

export function writeOsvDetailCache(
    vulnId: string,
    edgeCache: Cache | null,
    value: Record<string, unknown>,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
    budget?: SubrequestBudget,
): void {
    const canWriteEdge =
        edgeCache !== null && (!budget || budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE));
    osvDetailCache.write(
        canWriteEdge ? edgeCache : null,
        vulnId,
        value,
        OSV_DETAIL_CACHE_TTL_MS,
        nowMs,
        waitUntilFn,
    );
}

export function readRegistryItemMemory(key: string, nowMs: number): RegistryLookupResult | null {
    return registryItemCache.readMemory(key, nowMs);
}

export async function readRegistryItemCache(
    key: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<RegistryLookupResult | null> {
    return registryItemCache.read(edgeCache, key, nowMs);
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
    const canWriteEdge =
        edgeCache !== null && (!budget || budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE));
    registryItemCache.write(
        canWriteEdge ? edgeCache : null,
        key,
        stored,
        ttlMs,
        nowMs,
        waitUntilFn,
    );
}

export function getPackageAuditMemoryCacheSizesForTest(): {
    osvDetails: number;
    registryItems: number;
} {
    return {
        osvDetails: osvDetailCache.size,
        registryItems: registryItemCache.size,
    };
}

export function resetPackageAuditCacheForTest(): void {
    osvDetailCache.clear();
    registryItemCache.clear();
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
