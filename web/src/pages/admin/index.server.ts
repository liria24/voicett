import { defineHandler, defineHead } from "void";
import type { EnvRecord } from "../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../server/owner";
import { fetchRailwayCostSnapshot } from "../../server/railway-client";
import {
    fetchVoicettOverviewEnvelope,
    fetchVoicettTimeSeries,
} from "../../server/voicett-client";
import type { OverviewEnvelope, OwnerProfile } from "../../types/dashboard";
import type { RailwayCostSnapshot } from "../../types/railway";
import type { AdminTimeSeriesResponse } from "../../types/voicett";

export interface AdminIndexProps {
    owner: OwnerProfile;
    initialOverview: OverviewEnvelope;
    initialSeries: AdminTimeSeriesResponse | null;
    initialRailway: RailwayCostSnapshot;
}

export const head = defineHead(() => ({
    title: "稼働状況 - voicett Admin",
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
    const [initialOverview, initialSeries, initialRailway] = await Promise.all([
        fetchVoicettOverviewEnvelope(env),
        fetchVoicettTimeSeries(env, "24h").catch(() => null),
        fetchRailwayCostSnapshot(env, { range: "24h" }),
    ]);

    return {
        owner,
        initialOverview,
        initialSeries,
        initialRailway,
    };
});
