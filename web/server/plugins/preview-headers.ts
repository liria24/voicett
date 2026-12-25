import { definePlugin } from "nitro";

import { isPreviewRequest } from "../utils/preview-access";
import { getRuntimeEnv } from "../utils/runtime-env";

/**
 * Guarantees every response served by a Cloudflare Workers Preview deployment carries strict
 * noindex and no-store headers, even for routes like `/uptime` and `/changelog` that emit public
 * cache headers in production.
 */
export default definePlugin((nitro) => {
    nitro.hooks.hook("response", (res, event) => {
        const env = getRuntimeEnv(event);
        if (!isPreviewRequest(env, event.req.url)) {
            return;
        }
        res.headers.set("X-Robots-Tag", "noindex, nofollow, noarchive");
        res.headers.set("Cache-Control", "private, no-store");
        res.headers.set("CDN-Cache-Control", "no-store");
        res.headers.set("Referrer-Policy", "no-referrer");
    });
});
