import { defineHandler } from "vite-hub/server";
import type { PublicUptimeResponse } from "../../../shared/types/voicett";
import { fetchPublicUptime } from "../../utils/public-uptime";
import { getRuntimeEnv, scheduleWaitUntil } from "../../utils/runtime-env";
import { normalizeUptimeWindow } from "../../utils/voicett-client";

export default defineHandler(async (event): Promise<PublicUptimeResponse> => {
    const env = getRuntimeEnv(event);
    const reqUrl = new URL(event.req.url);
    const window = normalizeUptimeWindow(reqUrl.searchParams.get("window") ?? undefined);

    const payload = await fetchPublicUptime(env, window, {
        cacheOrigin: reqUrl.origin,
        waitUntil: (promise) => scheduleWaitUntil(event, promise),
    });

    if (payload.status === "outage") {
        event.res.headers.set(
            "Cache-Control",
            "public, max-age=15, s-maxage=15, stale-while-revalidate=60",
        );
        event.res.headers.set(
            "CDN-Cache-Control",
            "public, max-age=15, stale-while-revalidate=60",
        );
    } else {
        event.res.headers.set(
            "Cache-Control",
            "public, max-age=30, s-maxage=60, stale-while-revalidate=300",
        );
        event.res.headers.set(
            "CDN-Cache-Control",
            "public, max-age=60, stale-while-revalidate=300",
        );
    }

    return payload;
});
