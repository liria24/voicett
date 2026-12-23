import { defineAdminApiHandler } from "../../../server/admin-api";
import { fetchVoicettOverviewEnvelope } from "../../../server/voicett-client";

export const GET = defineAdminApiHandler(async ({ c, env, refresh }) => {
    const envelope = await fetchVoicettOverviewEnvelope(env, { refresh });
    return c.json(envelope);
});
