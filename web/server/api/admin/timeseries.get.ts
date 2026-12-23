import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchVoicettTimeSeries, normalizeTimeRange } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh, query }) => {
        const range = normalizeTimeRange(query.get("range") ?? undefined);
        return fetchVoicettTimeSeries(env, range, { refresh });
    },
    {
        error: "timeseries_unavailable",
        message: "Unable to load time-series metrics.",
    },
);
