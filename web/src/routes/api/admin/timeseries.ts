import { defineHandler } from "void";
import type { EnvRecord } from "../../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../../server/owner";
import {
    VoicettApiError,
    fetchVoicettTimeSeries,
    normalizeTimeRange,
} from "../../../server/voicett-client";

export const GET = defineHandler(async (c) => {
    try {
        await requireOwner(c);
    } catch (err) {
        if (err instanceof OwnerForbiddenError) {
            return c.json({ error: "forbidden", message: err.message }, 403);
        }
        throw err;
    }

    const env = c.env as unknown as EnvRecord;
    const range = normalizeTimeRange(c.req.query("range"));
    try {
        const data = await fetchVoicettTimeSeries(env, range);
        c.header("Cache-Control", "private, no-store");
        return c.json(data);
    } catch (err) {
        const status = err instanceof VoicettApiError ? 502 : 500;
        return c.json(
            {
                error: "timeseries_unavailable",
                message: "Unable to load time-series metrics.",
            },
            status,
        );
    }
});
