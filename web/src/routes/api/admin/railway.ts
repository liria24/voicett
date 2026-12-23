import { defineAdminApiHandler } from "../../../server/admin-api";
import { fetchRailwayCostSnapshot, normalizeRailwayRange } from "../../../server/railway-client";

export const GET = defineAdminApiHandler(async ({ c, env, refresh }) => {
    const range = normalizeRailwayRange(c.req.query("range"));
    const includeMetrics = c.req.query("metrics") !== "0";
    const snapshot = await fetchRailwayCostSnapshot(env, { range, includeMetrics, refresh });
    return c.json(snapshot);
});
