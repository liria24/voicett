import type {
    SecurityScannerStatus,
    SourceControlCiRunItem,
    SourceControlRateLimit,
    SourceControlRepoInfo,
    SourceControlSecurityAlert,
} from "../../../shared/types/source-control";
import { createTwoTierCache, edgeCacheRequest, getEdgeCache } from "../edge-cache";
import { isRecord } from "../env";
import type { EnvRecord } from "../env";
import { invalidateSwrCache, invalidateSwrMemoryCache } from "../source-control-cache";
import { buildSnapshotCacheKey, SOURCE_CONTROL_CACHE_PREFIX } from "./config";
import type { SourceControlConfig } from "./config";

const UNAVAILABLE_SCANNER_CACHE_TTL_MS = 6 * 60 * 60 * 1000;
const MAX_SC_CACHE_ENTRIES = 64;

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

const commonRepoCache = createTwoTierCache<CommonRepoSlice>({
    prefix: SOURCE_CONTROL_CACHE_PREFIX,
    namespace: "repo-common",
    maxEntries: MAX_SC_CACHE_ENTRIES,
    validateValue: (value): value is CommonRepoSlice => isRecord(value),
});

const unavailableScannerCache = createTwoTierCache<true>({
    prefix: SOURCE_CONTROL_CACHE_PREFIX,
    namespace: "scanner-unavail",
    maxEntries: MAX_SC_CACHE_ENTRIES,
    validateValue: (value): value is true => value === true,
    parseLegacy: (raw) =>
        isRecord(raw) && typeof raw.expiresAt === "number"
            ? { value: true as const, expiresAt: raw.expiresAt }
            : null,
});

export function clearRepoCommonCaches(): void {
    commonRepoCache.clear();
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
    return (await unavailableScannerCache.read(edgeCache, key, nowMs)) === true;
}

export function markScannerUnavailable(
    repoFullName: string,
    kind: "code_scanning" | "secret",
    edgeCache: Cache | null,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    unavailableScannerCache.write(
        edgeCache,
        `${repoFullName}:${kind}`,
        true,
        UNAVAILABLE_SCANNER_CACHE_TTL_MS,
        nowMs,
        waitUntilFn,
    );
}

export async function readCommonRepoCache(
    cacheKey: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<CommonRepoSlice | null> {
    return commonRepoCache.read(edgeCache, cacheKey, nowMs);
}

export function writeCommonRepoCache(
    cacheKey: string,
    slice: CommonRepoSlice,
    ttlMs: number,
    edgeCache: Cache | null,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    commonRepoCache.write(edgeCache, cacheKey, slice, ttlMs, nowMs, waitUntilFn);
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
        commonRepoCache.clear();
    } else {
        const normalized = repoFullName.trim().toLowerCase();
        const suffix = `:${normalized}`;
        commonRepoCache.deleteMatching((key) => key === normalized || key.endsWith(suffix));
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
