import { defineAdminApiHandler } from "../../../server/admin-api";
import { fetchVoicettDailyActivity } from "../../../server/voicett-client";

export const GET = defineAdminApiHandler(
    async ({ c, env, refresh }) => {
        const rawDays = Number(c.req.query("days") ?? "365");
        const days =
            Number.isFinite(rawDays) && rawDays > 0
                ? Math.min(365, Math.max(30, Math.trunc(rawDays)))
                : 365;
        const data = await fetchVoicettDailyActivity(env, days, { refresh });
        return c.json(data);
    },
    {
        error: "activity_unavailable",
        message: "Unable to load daily activity.",
    },
);
