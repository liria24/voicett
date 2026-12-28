import { HTTPError } from "vite-hub/server";

import type { AdminChangelogResyncResponse } from "../../../../shared/types/voicett";
import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
    requirePositiveSafeInt,
} from "../../../utils/admin-api";
import { syncPublishedChangelogToGitHubAndPersist } from "../../../utils/changelog-publish-sync";
import { mapChangelogUpstreamError } from "../../../utils/changelog-validation";
import { refreshAndPurgePublicChangelogCaches } from "../../../utils/public-changelog";
import { syncVoicettChangelogDiscord } from "../../../utils/voicett-client";

/**
 * Explicitly resyncs a published changelog entry to external destinations:
 * 1. Updates (or posts) the Discord official #announcements message via Go Bot.
 * 2. Updates (or creates) the GitHub Release + tag via GitHub App.
 * 3. Refreshes & purges Web `/changelog` and Atom feed caches.
 */
export default defineAdminApiHandler(
    async ({ event, env }): Promise<AdminChangelogResyncResponse> => {
        const body = await readJsonObjectBody(event);
        const id = requirePositiveSafeInt(
            body.id,
            "invalid_id",
            "Changelog id must be a positive integer.",
        );

        try {
            const discordRes = await syncVoicettChangelogDiscord(env, id);
            if (discordRes.item.status !== "published") {
                throw createAdminHttpError(
                    400,
                    "not_published",
                    "Only published changelog entries can be synced externally.",
                );
            }
            const ghRes = await syncPublishedChangelogToGitHubAndPersist(env, discordRes.item);
            await refreshAndPurgePublicChangelogCaches(env);

            return {
                timestamp: new Date().toISOString(),
                item: ghRes.item,
                discord_synced: !discordRes.discord_warning,
                ...(discordRes.discord_warning
                    ? { discord_warning: discordRes.discord_warning }
                    : {}),
                github_synced: ghRes.githubSynced,
                ...(ghRes.githubWarning ? { github_warning: ghRes.githubWarning } : {}),
                ...(discordRes.crossposted ? { crossposted: true } : {}),
            };
        } catch (err) {
            if (err instanceof HTTPError) {
                throw err;
            }
            mapChangelogUpstreamError(err, "sync");
        }
    },
    {
        error: "changelog_resync_failed",
        message: "Unable to resync changelog entry externally.",
    },
);
