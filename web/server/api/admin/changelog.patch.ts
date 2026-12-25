import { HTTPError } from "vite-hub/server";

import {
    defineAdminApiHandler,
    readJsonObjectBody,
    requirePositiveSafeInt,
} from "../../utils/admin-api";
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
            fields: [
                patch.title_ja,
                patch.summary_ja,
                patch.body_ja,
                patch.title_en,
                patch.summary_en,
                patch.body_en,
            ],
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
