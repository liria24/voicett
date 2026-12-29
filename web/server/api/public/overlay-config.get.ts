import { defineHandler } from "vite-hub/server";

import { deriveObsWsUrl } from "../../../shared/utils/overlay-url";
import { getServerEnv } from "../../utils/runtime-env";

/**
 * Serves only the non-secret public OBS WebSocket endpoint derived from `appEnv`
 * (`VOICETT_OBS_WS_URL` / public `VOICETT_API_BASE_URL`). Never exposes secrets or
 * internal-only hostnames.
 */
export default defineHandler((event) => {
    const serverEnv = getServerEnv(event);
    const wsUrl = deriveObsWsUrl(serverEnv.voicett.obsWsUrl, serverEnv.voicett.apiBaseUrl);

    event.res.headers.set("Cache-Control", "public, max-age=3600, stale-while-revalidate=86400");
    event.res.headers.set("Referrer-Policy", "no-referrer");
    event.res.headers.set("X-Robots-Tag", "noindex, nofollow");

    return { wsUrl };
});
