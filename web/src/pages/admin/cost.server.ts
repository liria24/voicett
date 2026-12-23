import { defineHandler, defineHead } from "void";
import type { EnvRecord } from "../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../server/owner";
import { fetchRailwayCostSnapshot } from "../../server/railway-client";
import { fetchVoicettGuilds, fetchVoicettOverviewEnvelope } from "../../server/voicett-client";
import type { OverviewEnvelope, OwnerProfile } from "../../types/dashboard";
import type { RailwayCostSnapshot } from "../../types/railway";
import type { AdminGuildsResponse } from "../../types/voicett";

export interface AdminCostProps {
    owner: OwnerProfile;
    initialRailway: RailwayCostSnapshot;
    initialOverview: OverviewEnvelope;
    initialGuilds30d: AdminGuildsResponse | null;
}

export const head = defineHead(() => ({
    title: "コスト & Railway - voicett Admin",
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
    const [initialRailway, initialOverview, initialGuilds30d] = await Promise.all([
        fetchRailwayCostSnapshot(env, { range: "24h" }),
        fetchVoicettOverviewEnvelope(env),
        fetchVoicettGuilds(env, "30d", 200).catch(() => null),
    ]);

    return {
        owner,
        initialRailway,
        initialOverview,
        initialGuilds30d,
    };
});
