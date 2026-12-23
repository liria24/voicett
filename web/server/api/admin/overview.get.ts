import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchVoicettOverviewEnvelope } from "../../utils/voicett-client";

export default defineAdminApiHandler(async ({ env, refresh }) => {
    return fetchVoicettOverviewEnvelope(env, { refresh });
});
