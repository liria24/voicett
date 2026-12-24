import { defineAdminApiHandler } from "../../utils/admin-api";
import {
    fetchCloudflareCostSnapshot,
    normalizeCloudflareRange,
} from "../../utils/cloudflare-client";

export default defineAdminApiHandler(async ({ env, refresh, query, waitUntil }) => {
    const range = normalizeCloudflareRange(query.get("range") ?? undefined);
    return fetchCloudflareCostSnapshot(env, {
        range,
        refresh,
        waitUntil,
    });
});
