import type {
    SecurityScannerStatus,
    SourceControlCiRunItem,
    SourceControlRateLimit,
    SourceControlRepoInfo,
    SourceControlSecurityAlert,
} from "../../../shared/types/source-control";
import {
    edgeCacheRequest,
    getEdgeCache,
    setBoundedMapEntry,
    touchLruMapEntry,
    writeEdgeJsonCache,
} from "../edge-cache";
import { isRecord } from "../env";
import type { EnvRecord } from "../env";
import { invalidateSwrCache, invalidateSwrMemoryCache } from "../source-control-cache";
import { buildSnapshotCacheKey, SOURCE_CONTROL_CACHE_PREFIX } from "./config";
import type { SourceControlConfig } from "./config";

const UNAVAILABLE_SCANNER_CACHE_TTL_MS = 6 * 60 * 60 * 1000;
const MAX_SC_CACHE_ENTRIES = 64;

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

export interface CommonRepoSlice {
    fetched_at: string;
    repo: SourceControlRepoInfo;
    repo_ok: boolean;
    ci_runs: SourceControlCiRunItem[];
    ci_ok: boolean;
    ci_rate_limit?: SourceControlRateLimit;
    security_alerts: SourceControlSecurityAlert[];
    security_sources: SecurityScannerStatus[];
    errors: string[];
}

const commonMemoryCache = new Map<string, MemoryCacheEntry<CommonRepoSlice>>();
const unavailableScannerCache = new Map<string, MemoryCacheEntry<true>>();

export function clearRepoCommonCaches(): void {
    commonMemoryCache.clear();
    unavailableScannerCache.clear();
}

export function commonRepoCacheKey(appId: number | undefined, repoFullName: string): string {
    return `${appId ?? "provider"}:${repoFullName.trim().toLowerCase()}`;
}

export async function isScannerCachedUnavailable(
    repoFullName: string,
    kind: "code_scanning" | "secret",
    edgeCache: Cache | null,
    nowMs: number,
): Promise<boolean> {
    const key = `${repoFullName}:${kind}`;
    const mem = unavailableScannerCache.get(key);
    if (mem && mem.expiresAt > nowMs) {
        return true;
    }
    if (edgeCache) {
        try {
            const res = await edgeCache.match(
                edgeCacheRequest(SOURCE_CONTROL_CACHE_PREFIX, "scanner-unavail", key),
            );
            if (res) {
                const raw: unknown = await res.json();
                const parsed = raw as { expiresAt?: unknown };
                if (typeof parsed.expiresAt === "number" && parsed.expiresAt > nowMs) {
                    setBoundedMapEntry(
                        unavailableScannerCache,
                        key,
                        { value: true, expiresAt: parsed.expiresAt },
                        MAX_SC_CACHE_ENTRIES,
                    );
                    return true;
                }
            }
        } catch {
            // Fall through to live check.
        }
    }
    return false;
}

export function markScannerUnavailable(
    repoFullName: string,
    kind: "code_scanning" | "secret",
    edgeCache: Cache | null,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    const key = `${repoFullName}:${kind}`;
    const expiresAt = nowMs + UNAVAILABLE_SCANNER_CACHE_TTL_MS;
    setBoundedMapEntry(
        unavailableScannerCache,
        key,
        { value: true, expiresAt },
        MAX_SC_CACHE_ENTRIES,
    );
    writeEdgeJsonCache(
        edgeCache,
        edgeCacheRequest(SOURCE_CONTROL_CACHE_PREFIX, "scanner-unavail", key),
        { expiresAt },
        Math.floor(UNAVAILABLE_SCANNER_CACHE_TTL_MS / 1000),
        waitUntilFn,
    );
}

export async function readCommonRepoCache(
    cacheKey: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<CommonRepoSlice | null> {
    const hit = commonMemoryCache.get(cacheKey);
    if (hit) {
        if (hit.expiresAt > nowMs) {
            touchLruMapEntry(commonMemoryCache, cacheKey, hit);
            return hit.value;
        }
        commonMemoryCache.delete(cacheKey);
    }
    if (edgeCache) {
        try {
            const res = await edgeCache.match(
                edgeCacheRequest(SOURCE_CONTROL_CACHE_PREFIX, "repo-common", cacheKey),
            );
            if (res) {
                const raw: unknown = await res.json();
                if (
                    isRecord(raw) &&
                    "value" in raw &&
                    isRecord(raw.value) &&
                    typeof raw.expiresAt === "number" &&
                    raw.expiresAt > nowMs
                ) {
                    const slice = raw.value as unknown as CommonRepoSlice;
                    setBoundedMapEntry(
                        commonMemoryCache,
                        cacheKey,
                        { value: slice, expiresAt: raw.expiresAt },
                        MAX_SC_CACHE_ENTRIES,
                        { nowMs, getExpiresAt: (v) => v.expiresAt },
                    );
                    return slice;
                }
            }
        } catch {
            // Fall through to live fetch on edge cache errors.
        }
    }
    return null;
}

export function writeCommonRepoCache(
    cacheKey: string,
    slice: CommonRepoSlice,
    ttlMs: number,
    edgeCache: Cache | null,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    const expiresAt = nowMs + ttlMs;
    setBoundedMapEntry(
        commonMemoryCache,
        cacheKey,
        { value: slice, expiresAt },
        MAX_SC_CACHE_ENTRIES,
        { nowMs, getExpiresAt: (v) => v.expiresAt },
    );
    writeEdgeJsonCache(
        edgeCache,
        edgeCacheRequest(SOURCE_CONTROL_CACHE_PREFIX, "repo-common", cacheKey),
        { value: slice, expiresAt },
        Math.max(1, Math.floor(ttlMs / 1000)),
        waitUntilFn,
    );
}

export async function invalidateSourceControlSnapshotCache(
    repoFullName?: string,
    options?: {
        env?: EnvRecord;
        config?: SourceControlConfig;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<void> {
    const edgeCache = getEdgeCache();
    const edgeDeletes: Array<Promise<unknown>> = [];

    if (!repoFullName) {
        commonMemoryCache.clear();
    } else {
        const normalized = repoFullName.trim().toLowerCase();
        const suffix = `:${normalized}`;
        for (const key of commonMemoryCache.keys()) {
            if (key === normalized || key.endsWith(suffix)) {
                commonMemoryCache.delete(key);
            }
        }
        if (edgeCache && options?.config?.appId) {
            const commonKey = commonRepoCacheKey(options.config.appId, repoFullName);
            edgeDeletes.push(
                edgeCache
                    .delete(edgeCacheRequest(SOURCE_CONTROL_CACHE_PREFIX, "repo-common", commonKey))
                    .catch(() => false),
            );
        }
    }

    const snapshotKeys = options?.config
        ? [
              buildSnapshotCacheKey(options.config, "open"),
              buildSnapshotCacheKey(options.config, "closed"),
          ]
        : undefined;

    if (options?.env || snapshotKeys) {
        await Promise.allSettled([
            invalidateSwrCache({
                namespace: "snapshot",
                keys: snapshotKeys,
                env: options?.env,
                useEdgeCache: true,
                waitUntil: options?.waitUntil,
            }),
            ...edgeDeletes,
        ]);
        return;
    }

    invalidateSwrMemoryCache("snapshot:");
    if (edgeDeletes.length > 0) {
        await Promise.allSettled(edgeDeletes);
    }
}
