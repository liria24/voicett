import { defineHandler } from "void";
import type { EnvRecord } from "../../../server/env";
import { OwnerForbiddenError, requireOwner } from "../../../server/owner";
import { VoicettApiError, fetchVoicettDailyActivity } from "../../../server/voicett-client";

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
    const rawDays = Number(c.req.query("days") ?? "365");
    const days = Number.isFinite(rawDays) && rawDays > 0 ? Math.min(365, Math.max(30, Math.trunc(rawDays))) : 365;
    try {
        const data = await fetchVoicettDailyActivity(env, days);
        c.header("Cache-Control", "private, no-store");
        return c.json(data);
    } catch (err) {
        const status = err instanceof VoicettApiError ? 502 : 500;
        return c.json(
            {
                error: "activity_unavailable",
                message: "Unable to load daily activity.",
            },
            status,
        );
    }
});
