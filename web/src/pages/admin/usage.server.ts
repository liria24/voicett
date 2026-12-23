import { defineHandler, defineHead } from "void";
import { createVoicettDefer, requireAdminPageOwner } from "../../server/admin-guard";
import {
    VoicettApiError,
    fetchVoicettDailyActivity,
    fetchVoicettGuilds,
    fetchVoicettOverviewEnvelope,
    fetchVoicettTimeSeries,
} from "../../server/voicett-client";

export const head = defineHead(() => ({
    title: "Usage - voicett",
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
            fetchVoicettTimeSeries(env, "7d", { token }),
        ),
        initialGuilds: voicett.deferNullable((token) =>
            fetchVoicettGuilds(env, "7d", 100, { token }),
        ),
        initialActivity: voicett.deferNullable((token) =>
            fetchVoicettDailyActivity(env, 365, { token }),
        ),
    };
});
