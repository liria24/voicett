import { HTTPError } from "vite-hub/server";

import {
    defineAdminApiHandler,
    readJsonObjectBody,
    requirePositiveSafeInt,
} from "../../utils/admin-api";
import { syncPublishedChangelogToGitHubAndPersist } from "../../utils/changelog-publish-sync";
import {
    checkChangelogDlp,
    mapChangelogUpstreamError,
    parseChangelogPatchBody,
} from "../../utils/changelog-validation";
import { refreshAndPurgePublicChangelogCaches } from "../../utils/public-changelog";
import { updateVoicettChangelog } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env, owner }) => {
        const body = await readJsonObjectBody(event);
        const id = requirePositiveSafeInt(
            body.id,
            "invalid_id",
            "Changelog id must be a positive integer.",
        );
        const patch = parseChangelogPatchBody(body);

        const dlpHits = checkChangelogDlp({
            event,
            env,
            source: "admin_api",
            slugOrId: `#${id}`,
            actorId: owner.discordId,
            fields: [patch.title_ja, patch.body_ja, patch.title_en, patch.body_en],
        });
        if (dlpHits.length > 0) {
            throw new HTTPError({
                status: 400,
                message: "Changelog content matched a sensitive secret or exfiltration pattern.",
                data: {
                    error: "dlp_blocked",
                    message:
                        "Changelog content matched a sensitive secret or exfiltration pattern.",
                },
            });
        }

        try {
            const res = await updateVoicettChangelog(env, id, patch);
            await refreshAndPurgePublicChangelogCaches(env);

            // Auto-sync GitHub Release only on initial publish transition (never auto-overwrite on
            // post-publish edits; explicit retries/overwrites go through POST /api/admin/changelog/resync).
            if (res.transitioned_to_published === true) {
                const gh = await syncPublishedChangelogToGitHubAndPersist(env, res.item);
                return {
                    ...res,
                    item: gh.item,
                    github_synced: gh.githubSynced,
                    ...(gh.githubWarning ? { github_warning: gh.githubWarning } : {}),
                };
            }
            return res;
        } catch (err) {
            mapChangelogUpstreamError(err, "update");
        }
    },
    {
        error: "changelog_update_failed",
        message: "Unable to update changelog entry.",
    },
);
