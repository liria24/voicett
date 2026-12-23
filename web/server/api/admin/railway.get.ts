import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchRailwayCostSnapshot, normalizeRailwayRange } from "../../utils/railway-client";
import { scheduleWaitUntil } from "../../utils/runtime-env";

export default defineAdminApiHandler(async ({ event, env, refresh, query }) => {
    const range = normalizeRailwayRange(query.get("range") ?? undefined);
    const includeMetrics = query.get("metrics") !== "0";
    return fetchRailwayCostSnapshot(env, {
        range,
        includeMetrics,
        refresh,
        waitUntil: (promise) => scheduleWaitUntil(event, promise),
    });
});
