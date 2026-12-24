import { defineHandler } from "vite-hub/server";
import { isCacheableUptimeHtmlUrl } from "../utils/public-uptime";

const UPTIME_HTML_CACHE_URL = "https://voicett.liria.me/__internal-cache/uptime-html-v2";
const DEFAULT_CLIENT_CACHE_CONTROL =
    "public, max-age=30, s-maxage=60, stale-while-revalidate=300";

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
 * Serves Cookie-independent Cloudflare Edge Cached SSR HTML for `/uptime` so repeated public
 * visits bypass Vue SSR + D1 entirely and respect outage-aware dynamic TTLs (15s vs 60s).
 */
export default defineHandler(async (event) => {
    if (!isCacheableUptimeHtmlRequest(event.req)) {
        return;
    }
    const edgeCache = getEdgeCache();
    if (!edgeCache) {
        return;
    }
    try {
        const cached = await edgeCache.match(new Request(UPTIME_HTML_CACHE_URL));
        if (!cached) {
            return;
        }
        const expiresAtMs = Number(cached.headers.get("x-uptime-expires-at") ?? "0");
        if (Number.isFinite(expiresAtMs) && expiresAtMs > Date.now()) {
            const clientCc = cached.headers.get("x-uptime-client-cc") ?? DEFAULT_CLIENT_CACHE_CONTROL;
            const headers = new Headers(cached.headers);
            headers.delete("x-uptime-expires-at");
            headers.delete("x-uptime-client-cc");
            headers.set("cache-control", clientCc);
            headers.set("x-uptime-cache", "HIT");
            return new Response(cached.body, {
                status: cached.status,
                headers,
            });
        }
        await cached.body?.cancel().catch(() => undefined);
    } catch {
        // Fall through to live SSR on edge cache errors.
    }
    return;
});
