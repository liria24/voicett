import { defer, defineHandler, defineHead } from "void";
import { createVoicettDefer, requireAdminPageOwner } from "../../server/admin-guard";
import { fetchRailwayCostSnapshot } from "../../server/railway-client";
import {
    VoicettApiError,
    fetchVoicettOverviewEnvelope,
    fetchVoicettTimeSeries,
    fetchVoicettUptime,
} from "../../server/voicett-client";

export const head = defineHead(() => ({
    title: "Overview - voicett",
}));

export const loader = defineHandler(async (c) => {
    const auth = await requireAdminPageOwner(c);
    if (!auth.ok) {
        return auth.response;
    }

    const { env } = auth;
    const voicett = createVoicettDefer(env);

    return {
        initialOverview: voicett.deferStrict(
            (token) => fetchVoicettOverviewEnvelope(env, { token }),
            (err) => ({
                online: false,
                latency_ms: 0,
                checked_at: new Date().toISOString(),
                error:
                    err instanceof VoicettApiError
                        ? `${err.code} (${err.status})`
                        : err instanceof Error
                          ? err.message
                          : "OIDC authentication failed",
                health: null,
                overview: null,
            }),
        ),
        initialSeries: voicett.deferNullable((token) =>
            fetchVoicettTimeSeries(env, "24h", { token }),
        ),
        initialUptime: voicett.deferNullable((token) =>
            fetchVoicettUptime(env, "72h", { token }),
        ),
        initialRailway: defer(() =>
            fetchRailwayCostSnapshot(env, { range: "24h", includeMetrics: false }),
        ),
    };
});
