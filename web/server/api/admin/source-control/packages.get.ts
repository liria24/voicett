import { defineAdminApiHandler } from "../../../utils/admin-api";
import {
    fetchSourceControlPackagesSnapshot,
    readCachedSourceControlPackagesSnapshot,
} from "../../../utils/package-audit";
import { scheduleWaitUntil } from "../../../utils/runtime-env";

export default defineAdminApiHandler(async ({ event, env, refresh, query }) => {
    const cacheOnly = query.get("cache_only") === "1";
    const waitUntil = (promise: Promise<unknown>) => scheduleWaitUntil(event, promise);

    if (cacheOnly && !refresh) {
        const cached = await readCachedSourceControlPackagesSnapshot(env, {
            revalidate: false,
            waitUntil,
        });
        return cached;
    }

    const cacheOrigin = new URL(event.req.url).origin;
    return fetchSourceControlPackagesSnapshot(env, {
        refresh,
        cacheOrigin,
        waitUntil,
    });
});
