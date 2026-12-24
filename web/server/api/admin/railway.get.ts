import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchRailwayCostSnapshot, normalizeRailwayRange } from "../../utils/railway-client";

export default defineAdminApiHandler(async ({ env, refresh, query, waitUntil }) => {
    const range = normalizeRailwayRange(query.get("range") ?? undefined);
    const includeMetrics = query.get("metrics") !== "0";
    return fetchRailwayCostSnapshot(env, {
        range,
        includeMetrics,
        refresh,
        waitUntil,
    });
});
