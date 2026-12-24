import { defineAdminApiHandler } from "../../../utils/admin-api";
import {
    fetchSourceControlPackagesSnapshot,
    readCachedSourceControlPackagesSnapshot,
} from "../../../utils/package-audit";

export default defineAdminApiHandler(async ({ env, refresh, query, waitUntil }) => {
    const cacheOnly = query.get("cache_only") === "1";

    if (cacheOnly && !refresh) {
        return readCachedSourceControlPackagesSnapshot(env, {
            revalidate: false,
            waitUntil,
        });
    }

    return fetchSourceControlPackagesSnapshot(env, {
        refresh,
        waitUntil,
    });
});
