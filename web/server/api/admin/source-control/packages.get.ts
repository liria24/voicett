import { defineAdminApiHandler } from "../../../utils/admin-api";
import { fetchSourceControlPackagesSnapshot } from "../../../utils/package-audit";
import { scheduleWaitUntil } from "../../../utils/runtime-env";

export default defineAdminApiHandler(async ({ event, env, refresh }) => {
    const cacheOrigin = new URL(event.req.url).origin;
    return fetchSourceControlPackagesSnapshot(env, {
        refresh,
        cacheOrigin,
        waitUntil: (promise) => scheduleWaitUntil(event, promise),
    });
});
