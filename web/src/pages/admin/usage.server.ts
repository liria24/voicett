import { defineHandler, defineHead } from "void";
import type { EnvRecord } from "../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../server/owner";
import {
    fetchVoicettGuilds,
    fetchVoicettOverviewEnvelope,
    fetchVoicettTimeSeries,
} from "../../server/voicett-client";
import type { OverviewEnvelope, OwnerProfile } from "../../types/dashboard";
import type { AdminGuildsResponse, AdminTimeSeriesResponse } from "../../types/voicett";

export interface AdminUsageProps {
    owner: OwnerProfile;
    initialOverview: OverviewEnvelope;
    initialSeries: AdminTimeSeriesResponse | null;
    initialGuilds: AdminGuildsResponse | null;
}

export const head = defineHead(() => ({
    title: "ユーザー運用 - voicett Admin",
}));

export const loader = defineHandler(async (c) => {
    let owner: OwnerProfile;
    try {
        owner = await requireOwner(c, { throwRedirect: "/login" });
    } catch (err) {
        if (err instanceof OwnerForbiddenError) {
            return c.redirect("/login?error=forbidden");
        }
        throw err;
    }

    const env = c.env as unknown as EnvRecord;
    const [initialOverview, initialSeries, initialGuilds] = await Promise.all([
        fetchVoicettOverviewEnvelope(env),
        fetchVoicettTimeSeries(env, "7d").catch(() => null),
        fetchVoicettGuilds(env, "7d", 100).catch(() => null),
    ]);

    return {
        owner,
        initialOverview,
        initialSeries,
        initialGuilds,
    };
});
