import { defineAdminApiHandler } from "../../../server/admin-api";
import { fetchVoicettTimeSeries, normalizeTimeRange } from "../../../server/voicett-client";

export const GET = defineAdminApiHandler(
    async ({ c, env, refresh }) => {
        const range = normalizeTimeRange(c.req.query("range"));
        const data = await fetchVoicettTimeSeries(env, range, { refresh });
        return c.json(data);
    },
    {
        error: "timeseries_unavailable",
        message: "Unable to load time-series metrics.",
    },
);
