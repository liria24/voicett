import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchRailwayCostSnapshot } from "../../utils/railway/cost-api";
import { normalizeRailwayRange } from "../../utils/railway/cost-calc";

export default defineAdminApiHandler(async ({ env, refresh, query, waitUntil }) => {
    const range = normalizeRailwayRange(query.get("range") ?? undefined);
    const includeMetrics = query.get("metrics") !== "0";
    return fetchRailwayCostSnapshot(env, {
        range,
        includeMetrics,
        includeDailyCosts: includeMetrics,
        refresh,
        waitUntil,
    });
});
