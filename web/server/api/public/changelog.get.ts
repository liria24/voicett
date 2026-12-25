import { defineHandler } from "vite-hub/server";

import type { PublicChangelogResponse } from "../../../shared/types/voicett";
import { fetchPublicChangelog } from "../../utils/public-changelog";
import { getRequestContext } from "../../utils/runtime-env";

export default defineHandler(async (event): Promise<PublicChangelogResponse> => {
    const { env, waitUntil } = getRequestContext(event);
    const payload = await fetchPublicChangelog(env, { waitUntil });

    if (payload.stale && payload.items.length === 0) {
        event.res.headers.set("Cache-Control", "no-store");
        event.res.headers.set("CDN-Cache-Control", "no-store");
    } else {
        event.res.headers.set(
            "Cache-Control",
            "public, max-age=60, s-maxage=300, stale-while-revalidate=600",
        );
        event.res.headers.set(
            "CDN-Cache-Control",
            "public, max-age=300, stale-while-revalidate=600",
        );
    }

    return payload;
});
