import type { InfraSnapshot } from "../../../shared/types/infra";
import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchCloudflareInfraSnapshot } from "../../utils/infra/cloudflare-infra";
import { fetchRailwayInfraSnapshot } from "../../utils/infra/railway-infra";

export default defineAdminApiHandler<InfraSnapshot>(
    async ({ env, refresh, waitUntil }) => {
        const nowMs = Date.now();
        const [core, web] = await Promise.all([
            fetchRailwayInfraSnapshot(env, { refresh, nowMs, waitUntil }),
            fetchCloudflareInfraSnapshot(env, { refresh, nowMs, waitUntil }),
        ]);
        return {
            fetched_at: new Date(nowMs).toISOString(),
            core,
            web,
        };
    },
    {
        error: "infra_snapshot_failed",
        message: "Failed to load infrastructure snapshot.",
    },
);
