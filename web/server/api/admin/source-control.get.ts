import { defineAdminApiHandler } from "../../utils/admin-api";
import { scheduleWaitUntil } from "../../utils/runtime-env";
import {
    fetchSourceControlSnapshot,
    normalizeSourceControlState,
    readCachedSourceControlSnapshot,
} from "../../utils/source-control-client";

export default defineAdminApiHandler(async ({ event, env, refresh, query }) => {
    const state = normalizeSourceControlState(query.get("state") ?? undefined);
    const cacheOnly = query.get("cache_only") === "1";
    const waitUntil = (promise: Promise<unknown>) => scheduleWaitUntil(event, promise);

    if (cacheOnly && !refresh) {
        const cached = await readCachedSourceControlSnapshot(env, {
            state,
            revalidate: false,
            waitUntil,
        });
        return cached;
    }

    const cacheOrigin = new URL(event.req.url).origin;
    return fetchSourceControlSnapshot(env, {
        state,
        refresh,
        cacheOrigin,
        waitUntil,
    });
});
