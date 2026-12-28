import { defineHandler, HTTPError } from "vite-hub/server";

import { normalizeChangelogVersion } from "../../../../shared/utils/changelog-text";
import { finalizePublishedChangelogWebAndGitHub } from "../../../utils/changelog-publish-sync";
import { requireBotSyncRequest } from "../../../utils/internal-jwt";
import { refreshAndPurgePublicChangelogCaches } from "../../../utils/public-changelog";
import { fetchVoicettChangelog } from "../../../utils/voicett-client";

/**
 * Internal endpoint called by the Go voicett Bot immediately after an owner publishes a draft
 * from the official Discord review channel. Authenticated via short-lived ES256 JWT.
 * Refreshes D1/Edge `/changelog` + Atom caches and creates/publishes the GitHub Release.
 */
export default defineHandler(async (event) => {
    const { env, body } = await requireBotSyncRequest(event, "changelog-post-publish");
    const entryId =
        typeof body.entry_id === "number" &&
        Number.isSafeInteger(body.entry_id) &&
        body.entry_id > 0
            ? body.entry_id
            : 0;
    const version = normalizeChangelogVersion(body.version);
    if (!entryId && !version) {
        throw new HTTPError({ status: 400, message: "entry_id or version is required." });
    }

    const list = await fetchVoicettChangelog(env, "published", 100, { refresh: true });
    const target = list.items.find(
        (item) => (entryId > 0 && item.id === entryId) || (version && item.version === version),
    );
    if (!target) {
        await refreshAndPurgePublicChangelogCaches(env, { prefetchedItems: list.items });
        throw new HTTPError({
            status: 404,
            message: "Published changelog entry was not found.",
        });
    }

    const outcome = await finalizePublishedChangelogWebAndGitHub(env, target, {
        prefetchedItems: list.items,
    });
    return {
        ok: true,
        entry_id: outcome.item.id,
        version: outcome.item.version,
        github_synced: outcome.githubSynced,
        github_release_url: outcome.item.github_release_url ?? "",
        ...(outcome.githubWarning ? { warning: outcome.githubWarning } : {}),
    };
});
