import { defineAdminApiHandler } from "../../utils/admin-api";
import {
    fetchCloudflareCostSnapshot,
    normalizeCloudflareRange,
} from "../../utils/cloudflare-client";
import { scheduleWaitUntil } from "../../utils/runtime-env";

export default defineAdminApiHandler(async ({ event, env, refresh, query }) => {
    const range = normalizeCloudflareRange(query.get("range") ?? undefined);
    return fetchCloudflareCostSnapshot(env, {
        range,
        refresh,
        waitUntil: (promise) => scheduleWaitUntil(event, promise),
    });
});
