import { defer, defineHandler, defineHead } from "void";
import type { EnvRecord } from "../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../server/owner";
import { fetchRailwayCostSnapshot } from "../../server/railway-client";
import {
    acquireVoicettAuthToken,
    fetchVoicettOverviewEnvelope,
    fetchVoicettTimeSeries,
    fetchVoicettUptime,
} from "../../server/voicett-client";
import type { OwnerProfile } from "../../types/dashboard";

export const head = defineHead(() => ({
    title: "Overview - voicett",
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
        initialOverview: defer(async () => {
            const token = await tokenPromise;
            return fetchVoicettOverviewEnvelope(env, { token });
        }),
        initialSeries: defer(async () => {
            const token = await tokenPromise;
            return fetchVoicettTimeSeries(env, "24h", { token }).catch(() => null);
        }),
        initialUptime: defer(async () => {
            const token = await tokenPromise;
            return fetchVoicettUptime(env, "72h", { token }).catch(() => null);
        }),
        initialRailway: defer(async () => fetchRailwayCostSnapshot(env, { range: "24h" })),
    };
});
