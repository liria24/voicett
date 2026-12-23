import { defer, defineHandler, defineHead } from "void";
import { createVoicettDefer, requireAdminPageOwner } from "../../server/admin-guard";
import { fetchRailwayCostSnapshot } from "../../server/railway-client";
import { fetchVoicettGuilds } from "../../server/voicett-client";

export const head = defineHead(() => ({
    title: "Cost - voicett",
}));

export const loader = defineHandler(async (c) => {
    const auth = await requireAdminPageOwner(c);
    if (!auth.ok) {
        return auth.response;
    }

    const { env } = auth;
    const voicett = createVoicettDefer(env);

    return {
        initialRailway: defer(() => fetchRailwayCostSnapshot(env, { range: "24h" })),
        initialGuilds30d: voicett.deferNullable((token) =>
            fetchVoicettGuilds(env, "30d", 200, { token }),
        ),
    };
});
