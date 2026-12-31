import type { AdminSearchResponse } from "../../../shared/types/search";
import { defineAdminApiHandler } from "../../utils/admin-api";
import { normalizeAdminSearchScope, searchAdminConsoleD1 } from "../../utils/admin-search";

export default defineAdminApiHandler(
    async ({ env, query, waitUntil }): Promise<AdminSearchResponse> => {
        const q = (query.get("q") ?? "").trim();
        const scope = normalizeAdminSearchScope(query.get("scope"));
        const rawLimit = Number.parseInt(query.get("limit") ?? "", 10);
        const limit = Number.isFinite(rawLimit) ? rawLimit : undefined;

        return searchAdminConsoleD1(env, {
            query: q,
            scope,
            limit,
            waitUntil,
        });
    },
    {
        error: "search_unavailable",
        message: "Unable to execute admin console search.",
    },
);
