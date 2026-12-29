import { defineAdminApiHandler } from "../../utils/admin-api";
import {
    fetchOptionalBotSecurity,
    normalizeSecurityStatusFilter,
    querySecuritySnapshot,
} from "../../utils/security-store";

export default defineAdminApiHandler(
    async ({ env, refresh, query, waitUntil }) => {
        const status = normalizeSecurityStatusFilter(query.get("status") ?? undefined);
        const summaryOnly = query.get("summary") === "1" || query.get("summary") === "true";
        const rawLimit = Number(query.get("limit") ?? (summaryOnly ? "10" : "100"));
        const incidentLimit =
            Number.isFinite(rawLimit) && rawLimit > 0 ? Math.min(200, Math.trunc(rawLimit)) : 100;
        const rawEventLimit = Number(query.get("event_limit") ?? "80");
        const includeEvents = !summaryOnly && rawEventLimit !== 0;
        const eventLimit =
            Number.isFinite(rawEventLimit) && rawEventLimit > 0
                ? Math.min(200, Math.trunc(rawEventLimit))
                : 80;
        const includeOrigins = !summaryOnly && query.get("include_origins") !== "0";
        const includeBot = !summaryOnly && query.get("include_bot") !== "0";

        const [snapshot, botRes] = await Promise.all([
            querySecuritySnapshot(env, {
                status,
                incidentLimit,
                eventLimit,
                includeEvents,
                includeOrigins,
                refresh,
                waitUntil,
            }),
            fetchOptionalBotSecurity(env, { includeBot, refresh }),
        ]);

        return {
            ...snapshot,
            bot_security: botRes.botSecurity,
            ...(botRes.botSecurityError ? { bot_security_error: botRes.botSecurityError } : {}),
        };
    },
    {
        error: "security_unavailable",
        message: "Unable to load security incidents.",
    },
);
