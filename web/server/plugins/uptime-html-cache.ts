import { definePlugin } from "nitro";
import { resolveRequestLocale } from "vite-hub/i18n/runtime";
import type { H3Event } from "vite-hub/server";

import { PUBLIC_I18N_CONFIG } from "../../shared/constants/i18n";
import { getEdgeCache, uptimeHtmlCacheUrl } from "../utils/edge-cache";
import { isCacheableUptimeHtmlResponse, isCacheableUptimeHtmlUrl } from "../utils/public-uptime";
import { scheduleWaitUntil } from "../utils/runtime-env";

const NORMAL_TTL_SECONDS = 60;
const OUTAGE_TTL_SECONDS = 15;

function extractTtlSeconds(cacheControl: string | null): number {
    if (!cacheControl) {
        return NORMAL_TTL_SECONDS;
    }
    const sMaxAge = /s-maxage=(\d+)/i.exec(cacheControl);
    if (sMaxAge?.[1]) {
        const parsed = Number.parseInt(sMaxAge[1], 10);
        if (Number.isFinite(parsed) && parsed > 0) {
            return Math.min(NORMAL_TTL_SECONDS, Math.max(OUTAGE_TTL_SECONDS, parsed));
        }
    }
    return NORMAL_TTL_SECONDS;
}

/**
 * Populates the locale-partitioned Cloudflare Edge Cache for rendered `/uptime` SSR HTML
 * using the dynamic `s-maxage` (15s on outage, 60s on operational) set by `uptime.vue`.
 * Strips `Vary` on the synthetic Worker Cache entry (since the cache URL already encodes the
 * resolved locale and `caches.default` rejects `Vary: Cookie`) while the live response and
 * cache-hit middleware both send `Vary: Accept-Language, Cookie` to clients and CDNs.
 */
export default definePlugin((nitro) => {
    nitro.hooks.hook("response", (res, event) => {
        if (!isCacheableUptimeHtmlResponse(res)) {
            return;
        }
        const req = event.req;
        if (req.method !== "GET" || !isCacheableUptimeHtmlUrl(req.url)) {
            return;
        }
        const edgeCache = getEdgeCache();
        if (!edgeCache) {
            return;
        }

        const locale = resolveRequestLocale(req.headers, PUBLIC_I18N_CONFIG);
        const clientCacheControl =
            res.headers.get("cache-control") ??
            "public, max-age=30, s-maxage=60, stale-while-revalidate=300";
        const ttlSec = extractTtlSeconds(clientCacheControl);
        const headers = new Headers(res.headers);
        headers.delete("set-cookie");
        headers.delete("vary");
        headers.set("x-uptime-expires-at", String(Date.now() + ttlSec * 1000));
        headers.set("x-uptime-client-cc", clientCacheControl);
        headers.set("x-uptime-cache", "HIT");
        headers.set("x-uptime-locale", locale);
        headers.set("cache-control", `public, max-age=${ttlSec}`);

        const cloned = res.clone();
        const cacheResponse = new Response(cloned.body, {
            status: res.status,
            headers,
        });
        scheduleWaitUntil(
            event as unknown as H3Event,
            edgeCache.put(new Request(uptimeHtmlCacheUrl(locale)), cacheResponse),
        );
    });
});
