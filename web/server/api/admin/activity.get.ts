import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchVoicettDailyActivity } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh, query }) => {
        const rawDays = Number(query.get("days") ?? "365");
        const days =
            Number.isFinite(rawDays) && rawDays > 0
                ? Math.min(365, Math.max(30, Math.trunc(rawDays)))
                : 365;
        return fetchVoicettDailyActivity(env, days, { refresh });
    },
    {
        error: "activity_unavailable",
        message: "Unable to load daily activity.",
    },
);
