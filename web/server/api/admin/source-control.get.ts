import { defineAdminApiHandler } from "../../utils/admin-api";
import {
    fetchSourceControlSnapshot,
    normalizeSourceControlState,
    readCachedSourceControlSnapshot,
} from "../../utils/source-control-client";

export default defineAdminApiHandler(async ({ env, refresh, query, waitUntil }) => {
    const state = normalizeSourceControlState(query.get("state") ?? undefined);
    const cacheOnly = query.get("cache_only") === "1";

    if (cacheOnly && !refresh) {
        return readCachedSourceControlSnapshot(env, {
            state,
            revalidate: false,
            waitUntil,
        });
    }

    return fetchSourceControlSnapshot(env, {
        state,
        refresh,
        waitUntil,
    });
});
