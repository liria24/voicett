import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchCloudflareCostSnapshot } from "../../utils/cloudflare/cost-api";
import { normalizeCloudflareRange } from "../../utils/cloudflare/cost-calc";

export default defineAdminApiHandler(async ({ env, refresh, query, waitUntil }) => {
    const range = normalizeCloudflareRange(query.get("range") ?? undefined);
    const includeMetrics = query.get("metrics") !== "0";
    return fetchCloudflareCostSnapshot(env, {
        range,
        includeMetrics,
        refresh,
        waitUntil,
    });
});
