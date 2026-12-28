import { resolveRequestLocale } from "vite-hub/i18n/runtime";
import { defineHandler } from "vite-hub/server";

import { PUBLIC_I18N_CONFIG } from "../../shared/constants/i18n";
import { getEdgeCache } from "../utils/edge-cache";
import { cancelResponseBody } from "../utils/http-client";
import { isPreviewRequest } from "../utils/preview-access";
import { matchPublicHtmlCacheRoute, PUBLIC_HTML_VARY } from "../utils/public-html-cache";
import { getRuntimeEnv } from "../utils/runtime-env";

/**
 * Serves locale-partitioned Cloudflare Edge Cached SSR HTML for public pages declared in
 * `PUBLIC_HTML_CACHE_ROUTES` (`/uptime`, `/changelog`) so repeated visits bypass Vue SSR + D1
 * while keeping `ja` and `en` responses strictly isolated.
 */
export default defineHandler(async (event) => {
    const req = event.req;
    if (req.method !== "GET" || isPreviewRequest(getRuntimeEnv(event), req.url)) {
        return;
    }
    const accept = req.headers.get("accept") ?? "";
    if (accept.includes("application/json") && !accept.includes("text/html")) {
        return;
    }
    const route = matchPublicHtmlCacheRoute(req.url);
    if (!route) {
        return;
    }
    const edgeCache = getEdgeCache();
    if (!edgeCache) {
        return;
    }

    const locale = resolveRequestLocale(req.headers, PUBLIC_I18N_CONFIG);
    const expiresHeader = `${route.headerPrefix}-expires-at`;
    const clientCcHeader = `${route.headerPrefix}-client-cc`;
    const cacheStatusHeader = `${route.headerPrefix}-cache`;
    const localeHeader = `${route.headerPrefix}-locale`;

    try {
        const cached = await edgeCache.match(new Request(route.cacheUrl(locale)));
        if (!cached) {
            return;
        }
        const expiresAtMs = Number(cached.headers.get(expiresHeader) ?? "0");
        if (Number.isFinite(expiresAtMs) && expiresAtMs > Date.now()) {
            const clientCc = cached.headers.get(clientCcHeader) ?? route.defaultClientCc;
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
