import { definePlugin } from "nitro";
import { resolveRequestLocale } from "vite-hub/i18n/runtime";

import { PUBLIC_I18N_CONFIG } from "../../shared/constants/i18n";
import { getEdgeCache } from "../utils/edge-cache";
import { isPreviewRequest } from "../utils/preview-access";
import { matchPublicHtmlCacheRoute } from "../utils/public-html-cache";
import { getRuntimeEnv, scheduleWaitUntil } from "../utils/runtime-env";

function extractTtlSeconds(cacheControl: string | null, minSec: number, maxSec: number): number {
    if (!cacheControl) {
        return maxSec;
    }
    const sMaxAge = /s-maxage=(\d+)/i.exec(cacheControl);
    if (sMaxAge?.[1]) {
        const parsed = Number.parseInt(sMaxAge[1], 10);
        if (Number.isFinite(parsed) && parsed > 0) {
            return Math.min(maxSec, Math.max(minSec, parsed));
        }
    }
    return maxSec;
}

/**
 * Populates locale-partitioned Cloudflare Edge Cache entries for rendered public SSR HTML
 * routes declared in `PUBLIC_HTML_CACHE_ROUTES`. Strips `Vary` on synthetic Worker Cache
 * entries (since the cache URL already encodes the resolved locale and `caches.default`
 * rejects `Vary: Cookie`) while live responses and cache-hit middleware both send
 * `Vary: Accept-Language, Cookie`.
 */
export default definePlugin((nitro) => {
    nitro.hooks.hook("response", (res, event) => {
        const req = event.req;
        if (req.method !== "GET" || isPreviewRequest(getRuntimeEnv(event), req.url)) {
            return;
        }

        const route = matchPublicHtmlCacheRoute(req.url);
        if (!route || !route.isCacheableResponse(res)) {
            return;
        }

        const edgeCache = getEdgeCache();
        if (!edgeCache) {
            return;
        }

        const locale = resolveRequestLocale(req.headers, PUBLIC_I18N_CONFIG);
        const clientCacheControl = res.headers.get("cache-control") ?? route.defaultClientCc;
        const ttlSec = extractTtlSeconds(clientCacheControl, route.minTtlSec, route.maxTtlSec);

        const headers = new Headers(res.headers);
        headers.delete("set-cookie");
        headers.delete("vary");
        headers.set(`${route.headerPrefix}-expires-at`, String(Date.now() + ttlSec * 1000));
        headers.set(`${route.headerPrefix}-client-cc`, clientCacheControl);
        headers.set(`${route.headerPrefix}-cache`, "HIT");
        headers.set(`${route.headerPrefix}-locale`, locale);
        headers.set("cache-control", `public, max-age=${ttlSec}`);

        const cloned = res.clone();
        const cacheResponse = new Response(cloned.body, {
            status: res.status,
            headers,
        });
        scheduleWaitUntil(event, edgeCache.put(new Request(route.cacheUrl(locale)), cacheResponse));
    });
});
