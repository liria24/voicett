import { defineMcpResource } from "vite-hub/mcp";

import { fetchRailwayCostSnapshot } from "../../utils/railway/cost-api";
import { getRequestContext } from "../../utils/runtime-env";
import { fetchVoicettOverviewEnvelope } from "../../utils/voicett-client";

export default defineMcpResource({
    uri: "voicett://status",
    title: "Live voicett Status",
    description:
        "Compact JSON snapshot of voicett bot health, active voice sessions, runtime memory, and estimated Railway spend.",
    mimeType: "application/json",
    async handler(_uri, { event }) {
        const { env, waitUntil } = getRequestContext(event);
        const [overview, railway] = await Promise.all([
            fetchVoicettOverviewEnvelope(env),
            fetchRailwayCostSnapshot(env, {
                range: "24h",
                includeMetrics: false,
                waitUntil,
            }),
        ]);

        const rt = overview.overview?.telemetry.runtime;
        return JSON.stringify(
            {
                checked_at: overview.checked_at,
                online: overview.online,
                latency_ms: overview.latency_ms,
                discord_connected: overview.overview?.discord_connected ?? false,
                uptime_seconds: overview.overview?.uptime_seconds ?? 0,
                total_guilds: overview.overview?.total_guilds ?? 0,
                active_vcs: rt?.residency.active_vcs ?? 0,
                residency_tier: rt?.residency.tier ?? null,
                memory_rss_mb: rt
                    ? Math.round(rt.parent_rss_mb + rt.voicevox_rss_mb + rt.ojt_rss_mb)
                    : null,
                requests_24h: overview.overview?.telemetry.last_24h.requests ?? 0,
                errors_24h: overview.overview?.telemetry.last_24h.errors ?? 0,
                railway_estimated_monthly_usd: railway.available
                    ? railway.estimated_monthly_usd
                    : null,
                railway_metered_monthly_usd: railway.available ? railway.metered_monthly_usd : null,
                railway_current_cycle_usd: railway.available ? railway.current_cycle_usd : null,
                latest_deployment_status: railway.latest_deployment?.status ?? null,
            },
            null,
            2,
        );
    },
});
