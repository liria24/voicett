import { defer, defineHandler, defineHead } from "void";
import type { EnvRecord } from "../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../server/owner";
import { fetchRailwayCostSnapshot } from "../../server/railway-client";
import {
    acquireVoicettAuthToken,
    fetchVoicettGuilds,
    fetchVoicettOverviewEnvelope,
} from "../../server/voicett-client";
import type { OwnerProfile } from "../../types/dashboard";

export const head = defineHead(() => ({
    title: "Cost - voicett",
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
    const tokenPromise = acquireVoicettAuthToken(env).catch(() => undefined);

    return {
        owner,
        initialRailway: defer(async () => fetchRailwayCostSnapshot(env, { range: "24h" })),
        initialOverview: defer(async () => {
            const token = await tokenPromise;
            return fetchVoicettOverviewEnvelope(env, { token });
        }),
        initialGuilds30d: defer(async () => {
            const token = await tokenPromise;
            return fetchVoicettGuilds(env, "30d", 200, { token }).catch(() => null);
        }),
    };
});
