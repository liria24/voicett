import { resolveRequestLocale } from "vite-hub/i18n/runtime";
import { defineHandler } from "vite-hub/server";

import { PUBLIC_I18N_CONFIG } from "../../shared/constants/i18n";
import { getEdgeCache, uptimeHtmlCacheUrl } from "../utils/edge-cache";
import { cancelResponseBody } from "../utils/http-client";
import { isCacheableUptimeHtmlUrl } from "../utils/public-uptime";

const DEFAULT_CLIENT_CACHE_CONTROL = "public, max-age=30, s-maxage=60, stale-while-revalidate=300";
const UPTIME_HTML_VARY = "Accept-Language, Cookie";

interface UptimeRequestLike {
    method: string;
    url: string;
    headers: Headers;
}

function isCacheableUptimeHtmlRequest(req: UptimeRequestLike): boolean {
    if (req.method !== "GET" || !isCacheableUptimeHtmlUrl(req.url)) {
        return false;
    }
    const accept = req.headers.get("accept") ?? "";
    if (accept.includes("application/json") && !accept.includes("text/html")) {
        return false;
    }
    return true;
}

/**
 * Serves locale-partitioned Cloudflare Edge Cached SSR HTML for `/uptime` so repeated public
 * visits bypass Vue SSR + D1 while keeping `en` and `ja` responses strictly isolated and
 * respecting outage-aware dynamic TTLs (15s vs 60s).
 */
export default defineHandler(async (event) => {
    if (!isCacheableUptimeHtmlRequest(event.req)) {
        return;
    }
    const edgeCache = getEdgeCache();
    if (!edgeCache) {
        return;
    }
    const locale = resolveRequestLocale(event.req.headers, PUBLIC_I18N_CONFIG);
    try {
        const cached = await edgeCache.match(new Request(uptimeHtmlCacheUrl(locale)));
        if (!cached) {
            return;
        }
        const expiresAtMs = Number(cached.headers.get("x-uptime-expires-at") ?? "0");
        if (Number.isFinite(expiresAtMs) && expiresAtMs > Date.now()) {
            const clientCc =
                cached.headers.get("x-uptime-client-cc") ?? DEFAULT_CLIENT_CACHE_CONTROL;
            const headers = new Headers(cached.headers);
            headers.delete("x-uptime-expires-at");
            headers.delete("x-uptime-client-cc");
            headers.set("cache-control", clientCc);
            headers.set("vary", UPTIME_HTML_VARY);
            headers.set("x-uptime-cache", "HIT");
            headers.set("x-uptime-locale", locale);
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
