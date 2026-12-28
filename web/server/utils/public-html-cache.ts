import { changelogHtmlCacheUrl, getEdgeCache, uptimeHtmlCacheUrl } from "./edge-cache";
import { extractPathnameFast } from "./security/request";

export const PUBLIC_HTML_VARY = "Accept-Language, Cookie";
const NON_CACHEABLE_CC_RE = /\b(?:private|no-store)\b/i;

/**
 * Checks whether a request URL targets `basePath` (or `${basePath}/`) with no query string,
 * avoiding `new URL(...)` allocation on every incoming request.
 */
export function isCacheablePublicHtmlUrl(rawUrl: string, basePath: string): boolean {
    const qIdx = rawUrl.indexOf("?");
    if (qIdx >= 0 && qIdx < rawUrl.length - 1) {
        return false;
    }
    const pathname = extractPathnameFast(rawUrl);
    return pathname === basePath || pathname === `${basePath}/`;
}

/**
 * Verifies a rendered public HTML response is safe to store in the shared Cloudflare Edge Cache.
 */
export function isCacheablePublicHtmlResponse(res: Response, cacheHeaderName: string): boolean {
    if (res.status !== 200) {
        return false;
    }
    if (res.headers.get(cacheHeaderName) === "HIT" || res.headers.has("set-cookie")) {
        return false;
    }
    const cacheControl = res.headers.get("cache-control");
    if (cacheControl && NON_CACHEABLE_CC_RE.test(cacheControl)) {
        return false;
    }
    const contentType = res.headers.get("content-type") ?? "";
    return contentType.includes("text/html");
}

/**
 * Resolves the Edge Cache instance for public snapshot loaders, disabling Edge Cache by default
 * when a custom `fetchImpl` is injected (e.g., isolated unit tests).
 */
export function resolvePublicEdgeCache(options?: {
    edgeCache?: Cache | null;
    fetchImpl?: unknown;
}): Cache | null {
    if (options?.edgeCache !== undefined) {
        return options.edgeCache;
    }
    return options?.fetchImpl ? null : getEdgeCache();
}

export interface PublicHtmlCacheRouteSpec {
    kind: "uptime" | "changelog";
    headerPrefix: string;
    defaultClientCc: string;
    minTtlSec: number;
    maxTtlSec: number;
    cacheUrl: (locale: string) => string;
    isCacheableUrl: (url: string) => boolean;
    isCacheableResponse: (res: Response) => boolean;
}

export const PUBLIC_HTML_CACHE_ROUTES: readonly PublicHtmlCacheRouteSpec[] = [
    {
        kind: "uptime",
        headerPrefix: "x-uptime",
        defaultClientCc: "public, max-age=30, s-maxage=60, stale-while-revalidate=300",
        minTtlSec: 15,
        maxTtlSec: 60,
        cacheUrl: uptimeHtmlCacheUrl,
        isCacheableUrl: (url) => isCacheablePublicHtmlUrl(url, "/uptime"),
        isCacheableResponse: (res) => isCacheablePublicHtmlResponse(res, "x-uptime-cache"),
    },
    {
        kind: "changelog",
        headerPrefix: "x-changelog",
        defaultClientCc: "public, max-age=60, s-maxage=300, stale-while-revalidate=600",
        minTtlSec: 60,
        maxTtlSec: 300,
        cacheUrl: changelogHtmlCacheUrl,
        isCacheableUrl: (url) => isCacheablePublicHtmlUrl(url, "/changelog"),
        isCacheableResponse: (res) => isCacheablePublicHtmlResponse(res, "x-changelog-cache"),
    },
];

export function matchPublicHtmlCacheRoute(url: string): PublicHtmlCacheRouteSpec | null {
    for (const route of PUBLIC_HTML_CACHE_ROUTES) {
        if (route.isCacheableUrl(url)) {
            return route;
        }
    }
    return null;
}
