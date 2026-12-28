import { getQuery } from "vite-hub/server";

import { defineAdminApiHandler } from "../../../utils/admin-api";
import { fetchRecentChangelogWorkflowRuns } from "../../../utils/changelog-github";

export default defineAdminApiHandler(
    async ({ event, env }) => {
        const query = getQuery(event);
        const rawLimit = typeof query.limit === "string" ? Number.parseInt(query.limit, 10) : 8;
        const limit = Number.isFinite(rawLimit) && rawLimit > 0 ? Math.min(20, rawLimit) : 8;
        return await fetchRecentChangelogWorkflowRuns(env, limit);
    },
    {
        error: "changelog_runs_failed",
        message: "Unable to load recent changelog workflow runs.",
    },
);
