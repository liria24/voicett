import { resolveRequestLocale } from "vite-hub/i18n/runtime";
import { defineHandler } from "vite-hub/server";

import { PUBLIC_I18N_CONFIG } from "../../shared/constants/i18n";
import { changelogHtmlCacheUrl, getEdgeCache, uptimeHtmlCacheUrl } from "../utils/edge-cache";
import { cancelResponseBody } from "../utils/http-client";
import { isPreviewRequest } from "../utils/preview-access";
import { isCacheableChangelogHtmlUrl } from "../utils/public-changelog";
import { isCacheableUptimeHtmlUrl } from "../utils/public-uptime";
import { getRuntimeEnv } from "../utils/runtime-env";

const DEFAULT_UPTIME_CLIENT_CC = "public, max-age=30, s-maxage=60, stale-while-revalidate=300";
const DEFAULT_CHANGELOG_CLIENT_CC = "public, max-age=60, s-maxage=300, stale-while-revalidate=600";
const PUBLIC_HTML_VARY = "Accept-Language, Cookie";

interface PublicHtmlRequestLike {
    method: string;
    url: string;
    headers: Headers;
}

type PublicHtmlRouteKind = "uptime" | "changelog";

function detectCacheablePublicHtmlRoute(req: PublicHtmlRequestLike): PublicHtmlRouteKind | null {
    if (req.method !== "GET") {
        return null;
    }
    const accept = req.headers.get("accept") ?? "";
    if (accept.includes("application/json") && !accept.includes("text/html")) {
        return null;
    }
    if (isCacheableUptimeHtmlUrl(req.url)) {
        return "uptime";
    }
    if (isCacheableChangelogHtmlUrl(req.url)) {
        return "changelog";
    }
    return null;
}

/**
 * Serves locale-partitioned Cloudflare Edge Cached SSR HTML for public pages (`/uptime` and
 * `/changelog`) so repeated visits bypass Vue SSR + D1 while keeping `ja` and `en` responses
 * strictly isolated.
 */
export default defineHandler(async (event) => {
    if (isPreviewRequest(getRuntimeEnv(event), event.req.url)) {
        return;
    }
    const kind = detectCacheablePublicHtmlRoute(event.req);
    if (!kind) {
        return;
    }
    const edgeCache = getEdgeCache();
    if (!edgeCache) {
        return;
    }
    const locale = resolveRequestLocale(event.req.headers, PUBLIC_I18N_CONFIG);
    const cacheUrl = kind === "uptime" ? uptimeHtmlCacheUrl(locale) : changelogHtmlCacheUrl(locale);
    const expiresHeader = kind === "uptime" ? "x-uptime-expires-at" : "x-changelog-expires-at";
    const clientCcHeader = kind === "uptime" ? "x-uptime-client-cc" : "x-changelog-client-cc";
    const cacheStatusHeader = kind === "uptime" ? "x-uptime-cache" : "x-changelog-cache";
    const localeHeader = kind === "uptime" ? "x-uptime-locale" : "x-changelog-locale";
    const defaultClientCc =
        kind === "uptime" ? DEFAULT_UPTIME_CLIENT_CC : DEFAULT_CHANGELOG_CLIENT_CC;

    try {
        const cached = await edgeCache.match(new Request(cacheUrl));
        if (!cached) {
            return;
        }
        const expiresAtMs = Number(cached.headers.get(expiresHeader) ?? "0");
        if (Number.isFinite(expiresAtMs) && expiresAtMs > Date.now()) {
            const clientCc = cached.headers.get(clientCcHeader) ?? defaultClientCc;
            const headers = new Headers(cached.headers);
            headers.delete(expiresHeader);
            headers.delete(clientCcHeader);
            headers.set("cache-control", clientCc);
            headers.set("vary", PUBLIC_HTML_VARY);
            headers.set(cacheStatusHeader, "HIT");
            headers.set(localeHeader, locale);
            return new Response(cached.body, {
                status: cached.status,
                headers,
            });
        }
        await cancelResponseBody(cached);
    } catch {
        // Fall through to live SSR on edge cache errors.
    }
    return;
});
