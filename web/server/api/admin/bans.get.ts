import type { ModerationBanTargetFilter } from "../../../shared/types/voicett";
import { createAdminHttpError, defineAdminApiHandler } from "../../utils/admin-api";
import { VoicettApiError, fetchVoicettBans } from "../../utils/voicett-client";

const VALID_TARGET_FILTERS: ReadonlySet<string> = new Set([
    "all",
    "discord_guild",
    "discord_user",
    "stream_account",
    "stream_source",
    "stream_viewer",
]);

export default defineAdminApiHandler(
    async ({ env, query, refresh }) => {
        const rawTarget = (query.get("target_type") ?? "all").trim().toLowerCase();
        const targetType: ModerationBanTargetFilter = VALID_TARGET_FILTERS.has(rawTarget)
            ? (rawTarget as ModerationBanTargetFilter)
            : "all";
        const rawExp = (query.get("include_expired") ?? "").trim().toLowerCase();
        const includeExpired = rawExp === "1" || rawExp === "true";

        try {
            return await fetchVoicettBans(env, targetType, includeExpired, { refresh });
        } catch (err) {
            if (err instanceof VoicettApiError && err.status === 400) {
                throw createAdminHttpError(400, err.code, err.message);
            }
            throw err;
        }
    },
    {
        error: "bans_fetch_failed",
        message: "Unable to load moderation bans.",
    },
);
