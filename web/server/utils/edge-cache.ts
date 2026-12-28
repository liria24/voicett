import { resolvePublicUrl } from "vite-hub/runtime";

const FALLBACK_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";

/**
 * Resolves the canonical public origin from ViteHub's `vitehub.publicUrl` / `VITEHUB_PUBLIC_URL`
 * configuration, falling back to `https://voicett.liria.me` when invoked outside a ViteHub build
 * (e.g., standalone unit tests).
 */
export function resolveEdgeCacheOrigin(): string {
    try {
        return resolvePublicUrl({ configuredOnly: true }) ?? FALLBACK_EDGE_CACHE_ORIGIN;
    } catch {
        return FALLBACK_EDGE_CACHE_ORIGIN;
    }
}

/**
 * Canonical internal origin for synthetic Cloudflare Edge Cache keys (`caches.default`)
 * and fallback public dashboard links when `PUBLIC_BASE_URL` is unset.
 */
export const DEFAULT_EDGE_CACHE_ORIGIN = resolveEdgeCacheOrigin();

export const UPTIME_HTML_CACHE_PREFIX = `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/uptime-html-v4`;
export const CHANGELOG_HTML_CACHE_PREFIX = `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/changelog-html-v2`;
export const CHANGELOG_FEED_CACHE_PREFIX = `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/changelog-feed-v1`;

/**
 * Builds the locale-partitioned synthetic Cloudflare Edge Cache URL for `/uptime` SSR HTML
 * so Japanese and English pages are cached independently without cross-locale leakage.
 */
export function uptimeHtmlCacheUrl(locale: string): string {
    const normalized = locale.trim().toLowerCase() || "ja";
    return `${UPTIME_HTML_CACHE_PREFIX}/${encodeURIComponent(normalized)}`;
}

/**
 * Builds the locale-partitioned synthetic Cloudflare Edge Cache URL for `/changelog` SSR HTML.
 */
export function changelogHtmlCacheUrl(locale: string): string {
    const normalized = locale.trim().toLowerCase() || "ja";
    return `${CHANGELOG_HTML_CACHE_PREFIX}/${encodeURIComponent(normalized)}`;
}

/**
 * Builds the locale-partitioned synthetic Cloudflare Edge Cache URL for `/changelog(.en).xml` Atom feeds.
 */
export function changelogFeedCacheUrl(locale: string): string {
    const normalized = locale.trim().toLowerCase() || "ja";
    return `${CHANGELOG_FEED_CACHE_PREFIX}/${encodeURIComponent(normalized)}`;
}

interface WorkerCacheStorage {
    default?: Cache;
}

export function getEdgeCache(): Cache | null {
    if (typeof caches === "undefined") {
        return null;
    }
    const storage = caches as unknown as WorkerCacheStorage;
    return storage.default ?? null;
}

/**
 * Builds a synthetic Cloudflare Edge Cache `Request` scoped under `resolveEdgeCacheOrigin()`.
 */
export function edgeCacheRequest(pathPrefix: string, namespace: string, cacheKey: string): Request {
    return new Request(
        `${resolveEdgeCacheOrigin()}${pathPrefix}/${encodeURIComponent(namespace)}/${encodeURIComponent(cacheKey)}`,
    );
}

/**
 * Schedules a detached background task via Cloudflare Workers `waitUntil` when present,
 * ensuring rejected promises never become unhandled rejections.
 */
export function scheduleWork(
    work: Promise<unknown>,
    waitUntil?: (promise: Promise<unknown>) => void,
): void {
    const safeWork = work.catch(() => undefined);
    if (waitUntil) {
        waitUntil(safeWork);
    } else {
        void safeWork;
    }
}

/**
 * Inserts/promotes an entry in a bounded LRU `Map` (deleting oldest keys beyond `maxSize`).
 * Optionally prunes expired entries before evicting active entries when `getExpiresAt` and `nowMs` are given.
 */
export function setBoundedMapEntry<K, V>(
    map: Map<K, V>,
    key: K,
    value: V,
    maxSize: number,
    options?: {
        nowMs?: number;
        getExpiresAt?: (entry: V) => number;
    },
): void {
    map.delete(key);
    map.set(key, value);
    if (map.size <= maxSize) {
        return;
    }
    if (options?.nowMs !== undefined && options.getExpiresAt) {
        const { nowMs, getExpiresAt } = options;
        for (const [candidateKey, candidate] of map) {
            if (getExpiresAt(candidate) <= nowMs) {
                map.delete(candidateKey);
            }
        }
    }
    while (map.size > maxSize) {
        const oldest = map.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        map.delete(oldest);
    }
}

/**
 * Promotes an existing key to most-recently-used position in a JS `Map`.
 */
export function touchLruMapEntry<K, V>(map: Map<K, V>, key: K, value: V): void {
    map.delete(key);
    map.set(key, value);
}

/**
 * Writes a JSON response to Cloudflare Edge Cache (`Cache-Control: public, max-age=...`)
 * asynchronously via `scheduleWork`. Never use for sensitive credentials such as Bearer tokens.
 */
export function writeEdgeJsonCache(
    edgeCache: Cache | null,
    req: Request,
    payload: unknown,
    maxAgeSeconds: number,
    waitUntil?: (promise: Promise<unknown>) => void,
): void {
    if (!edgeCache) {
        return;
    }
    const safeMaxAge = Math.max(1, Math.floor(maxAgeSeconds));
    const body = typeof payload === "string" ? payload : (JSON.stringify(payload) ?? "null");
    scheduleWork(
        edgeCache.put(
            req,
            new Response(body, {
                headers: {
                    "Content-Type": "application/json",
                    "Cache-Control": `public, max-age=${safeMaxAge}`,
                },
            }),
        ),
        waitUntil,
    );
}
