import { defineAdminApiHandler } from "../../utils/admin-api";
import { fetchVoicettChangelog, normalizeChangelogFilter } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ env, refresh, query }) => {
        const status = normalizeChangelogFilter(query.get("status") ?? "all");
        const rawLimit = Number(query.get("limit") ?? "100");
        const limit =
            Number.isFinite(rawLimit) && rawLimit > 0 ? Math.min(200, Math.trunc(rawLimit)) : 100;
        return fetchVoicettChangelog(env, status, limit, { refresh });
    },
    {
        error: "changelog_unavailable",
        message: "Unable to load changelog entries.",
    },
);
