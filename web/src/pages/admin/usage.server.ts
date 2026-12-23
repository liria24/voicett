import { defer, defineHandler, defineHead } from "void";
import type { EnvRecord } from "../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../server/owner";
import {
    acquireVoicettAuthToken,
    fetchVoicettDailyActivity,
    fetchVoicettGuilds,
    fetchVoicettOverviewEnvelope,
    fetchVoicettTimeSeries,
} from "../../server/voicett-client";
import type { OwnerProfile } from "../../types/dashboard";

export const head = defineHead(() => ({
    title: "Usage - voicett",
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
            return fetchVoicettTimeSeries(env, "7d", { token }).catch(() => null);
        }),
        initialGuilds: defer(async () => {
            const token = await tokenPromise;
            return fetchVoicettGuilds(env, "7d", 100, { token }).catch(() => null);
        }),
        initialActivity: defer(async () => {
            const token = await tokenPromise;
            return fetchVoicettDailyActivity(env, 365, { token }).catch(() => null);
        }),
    };
});
