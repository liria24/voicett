import type { H3Event } from "vite-hub/server";

import { buildChangelogAtomXml } from "./changelog-atom";
import {
    changelogFeedCacheUrl,
    getEdgeCache,
    resolveEdgeCacheOrigin,
    scheduleWork,
} from "./edge-cache";
import { readEnvString } from "./env";
import { isPreviewRequest } from "./preview-access";
import { fetchPublicChangelog } from "./public-changelog";
import { getRequestContext } from "./runtime-env";

/**
 * Serves the Japanese or English Atom 1.0 changelog feed directly from Sleep-Safe caches.
 * Uses locale-partitioned Cloudflare Edge Cache (`changelogFeedCacheUrl`) purged automatically
 * by `refreshAndPurgePublicChangelogCaches()`.
 */
const CLIENT_CC_HEADER = "X-Voicett-Client-CC";
const FRESH_CLIENT_CC = "public, max-age=300, s-maxage=600, stale-while-revalidate=1200";
const STALE_CLIENT_CC = "public, max-age=60, s-maxage=120, stale-while-revalidate=300";

export async function serveChangelogAtomFeed(
    event: H3Event,
    locale: "ja" | "en",
): Promise<Response> {
    const { env, waitUntil } = getRequestContext(event);
    const isPreview =
        isPreviewRequest(env, event.req.url) || event.res.headers.get("x-voicett-preview") === "1";
    const edgeCache = isPreview ? null : getEdgeCache();
    const cacheReq = new Request(changelogFeedCacheUrl(locale));

    if (edgeCache) {
        try {
            const cached = await edgeCache.match(cacheReq);
            if (cached) {
                const headers = new Headers(cached.headers);
                const clientCC = headers.get(CLIENT_CC_HEADER) ?? FRESH_CLIENT_CC;
                headers.delete(CLIENT_CC_HEADER);
                headers.set("Cache-Control", clientCC);
                headers.set("X-Changelog-Feed-Cache", "HIT");
                return new Response(cached.body, { status: cached.status, headers });
            }
        } catch {
            // Fall through to build from Sleep-Safe public changelog cache.
        }
    }

    const data = await fetchPublicChangelog(env, { waitUntil });
    const siteBaseUrl =
        readEnvString(env, "PUBLIC_BASE_URL")?.replace(/\/+$/, "") ?? resolveEdgeCacheOrigin();
    const xml = await buildChangelogAtomXml(data.items, locale, siteBaseUrl, data.checked_at);

    const cacheControl =
        data.stale && data.items.length === 0
            ? "no-store"
            : data.stale
              ? STALE_CLIENT_CC
              : FRESH_CLIENT_CC;

    const response = new Response(xml, {
        status: 200,
        headers: {
            "Content-Type": "application/atom+xml; charset=utf-8",
            "Cache-Control": cacheControl,
            "X-Content-Type-Options": "nosniff",
            "X-Changelog-Feed-Cache": "MISS",
        },
    });

    if (edgeCache && !(data.stale && data.items.length === 0)) {
        const edgeCopy = response.clone();
        edgeCopy.headers.set(CLIENT_CC_HEADER, cacheControl);
        edgeCopy.headers.set(
            "Cache-Control",
            data.stale ? "public, max-age=120" : "public, max-age=600",
        );
        scheduleWork(edgeCache.put(cacheReq, edgeCopy), waitUntil);
    }

    return response;
}
