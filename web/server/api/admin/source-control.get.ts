import { defineAdminApiHandler } from "../../utils/admin-api";
import { scheduleWaitUntil } from "../../utils/runtime-env";
import {
    fetchSourceControlSnapshot,
    normalizeSourceControlState,
} from "../../utils/source-control-client";

export default defineAdminApiHandler(async ({ event, env, refresh, query }) => {
    const state = normalizeSourceControlState(query.get("state") ?? undefined);
    const cacheOrigin = new URL(event.req.url).origin;
    return fetchSourceControlSnapshot(env, {
        state,
        refresh,
        cacheOrigin,
        waitUntil: (promise) => scheduleWaitUntil(event, promise),
    });
});
