import { definePlugin } from "nitro";
import type { H3Event } from "vite-hub/server";
import { scheduleWaitUntil } from "../utils/runtime-env";

const UPTIME_HTML_CACHE_URL = "https://voicett.liria.me/__internal-cache/uptime-html-v2";
const NORMAL_TTL_SECONDS = 60;
const OUTAGE_TTL_SECONDS = 15;

interface WorkerCacheStorage {
    default?: Cache;
}

function getEdgeCache(): Cache | null {
    if (typeof caches === "undefined") {
        return null;
    }
    const storage = caches as unknown as WorkerCacheStorage;
    return storage.default ?? null;
}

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
 * Populates the Cookie-independent Cloudflare Edge Cache for rendered `/uptime` SSR HTML
 * using the dynamic `s-maxage` (15s on outage, 60s on operational) set by `uptime.vue`.
 */
export default definePlugin((nitro) => {
    nitro.hooks.hook("response", (res, event) => {
        if (res.status !== 200) {
            return;
        }
        if (res.headers.get("x-uptime-cache") === "HIT" || res.headers.has("set-cookie")) {
            return;
        }
        const contentType = res.headers.get("content-type") ?? "";
        if (!contentType.includes("text/html")) {
            return;
        }
        const req = event.req;
        if (req.method !== "GET") {
            return;
        }
        const url = new URL(req.url);
        if ((url.pathname !== "/uptime" && url.pathname !== "/uptime/") || url.search.length > 0) {
            return;
        }
        const edgeCache = getEdgeCache();
        if (!edgeCache) {
            return;
        }

        const clientCacheControl =
            res.headers.get("cache-control") ??
            "public, max-age=30, s-maxage=60, stale-while-revalidate=300";
        const ttlSec = extractTtlSeconds(clientCacheControl);
        const headers = new Headers(res.headers);
        headers.delete("set-cookie");
        headers.set("x-uptime-expires-at", String(Date.now() + ttlSec * 1000));
        headers.set("x-uptime-client-cc", clientCacheControl);
        headers.set("x-uptime-cache", "HIT");
        headers.set("cache-control", `public, max-age=${ttlSec}`);

        const cloned = res.clone();
        const cacheResponse = new Response(cloned.body, {
            status: res.status,
            headers,
        });
        scheduleWaitUntil(
            event as unknown as H3Event,
            edgeCache.put(new Request(UPTIME_HTML_CACHE_URL), cacheResponse),
        );
    });
});
