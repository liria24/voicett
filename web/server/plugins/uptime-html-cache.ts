import { definePlugin } from "nitro";
import { resolveRequestLocale } from "vite-hub/i18n/runtime";
import type { H3Event } from "vite-hub/server";

import { PUBLIC_I18N_CONFIG } from "../../shared/constants/i18n";
import { changelogHtmlCacheUrl, getEdgeCache, uptimeHtmlCacheUrl } from "../utils/edge-cache";
import { isPreviewRequest } from "../utils/preview-access";
import {
    isCacheableChangelogHtmlResponse,
    isCacheableChangelogHtmlUrl,
} from "../utils/public-changelog";
import { isCacheableUptimeHtmlResponse, isCacheableUptimeHtmlUrl } from "../utils/public-uptime";
import { getRuntimeEnv, scheduleWaitUntil } from "../utils/runtime-env";

const UPTIME_NORMAL_TTL_SECONDS = 60;
const UPTIME_OUTAGE_TTL_SECONDS = 15;
const CHANGELOG_TTL_SECONDS = 300;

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
 * Populates locale-partitioned Cloudflare Edge Cache entries for rendered `/uptime` and
 * `/changelog` SSR HTML. Strips `Vary` on synthetic Worker Cache entries (since the cache URL
 * already encodes the resolved locale and `caches.default` rejects `Vary: Cookie`) while live
 * responses and cache-hit middleware both send `Vary: Accept-Language, Cookie`.
 */
export default definePlugin((nitro) => {
    nitro.hooks.hook("response", (res, event) => {
        const req = event.req;
        if (req.method !== "GET" || isPreviewRequest(getRuntimeEnv(event), req.url)) {
            return;
        }

        const isUptime = isCacheableUptimeHtmlUrl(req.url) && isCacheableUptimeHtmlResponse(res);
        const isChangelog =
            !isUptime &&
            isCacheableChangelogHtmlUrl(req.url) &&
            isCacheableChangelogHtmlResponse(res);
        if (!isUptime && !isChangelog) {
            return;
        }

        const edgeCache = getEdgeCache();
        if (!edgeCache) {
            return;
        }

        const locale = resolveRequestLocale(req.headers, PUBLIC_I18N_CONFIG);
        const defaultCc = isUptime
            ? "public, max-age=30, s-maxage=60, stale-while-revalidate=300"
            : "public, max-age=60, s-maxage=300, stale-while-revalidate=600";
        const clientCacheControl = res.headers.get("cache-control") ?? defaultCc;
        const ttlSec = isUptime
            ? extractTtlSeconds(
                  clientCacheControl,
                  UPTIME_OUTAGE_TTL_SECONDS,
                  UPTIME_NORMAL_TTL_SECONDS,
              )
            : extractTtlSeconds(clientCacheControl, 60, CHANGELOG_TTL_SECONDS);

        const headers = new Headers(res.headers);
        headers.delete("set-cookie");
        headers.delete("vary");
        if (isUptime) {
            headers.set("x-uptime-expires-at", String(Date.now() + ttlSec * 1000));
            headers.set("x-uptime-client-cc", clientCacheControl);
            headers.set("x-uptime-cache", "HIT");
            headers.set("x-uptime-locale", locale);
        } else {
            headers.set("x-changelog-expires-at", String(Date.now() + ttlSec * 1000));
            headers.set("x-changelog-client-cc", clientCacheControl);
            headers.set("x-changelog-cache", "HIT");
            headers.set("x-changelog-locale", locale);
        }
        headers.set("cache-control", `public, max-age=${ttlSec}`);

        const cloned = res.clone();
        const cacheResponse = new Response(cloned.body, {
            status: res.status,
            headers,
        });
        const cacheUrl = isUptime ? uptimeHtmlCacheUrl(locale) : changelogHtmlCacheUrl(locale);
        scheduleWaitUntil(
            event as unknown as H3Event,
            edgeCache.put(new Request(cacheUrl), cacheResponse),
        );
    });
});
