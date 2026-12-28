import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
} from "../../utils/admin-api";
import {
    finalizePublishedChangelogWebAndGitHub,
    withGitHubPublishSyncResult,
} from "../../utils/changelog-publish-sync";
import {
    checkChangelogDlp,
    mapChangelogUpstreamError,
    parseChangelogCreateBody,
} from "../../utils/changelog-validation";
import { createVoicettChangelog } from "../../utils/voicett-client";

export default defineAdminApiHandler(
    async ({ event, env, owner }) => {
        const body = await readJsonObjectBody(event);
        const payload = parseChangelogCreateBody(body);

        const dlpHits = checkChangelogDlp({
            event,
            env,
            source: "admin_api",
            slugOrId: payload.version,
            actorId: owner.discordId,
            fields: [payload.title_ja, payload.body_ja, payload.title_en, payload.body_en],
        });
        if (dlpHits.length > 0) {
            throw createAdminHttpError(
                400,
                "dlp_blocked",
                "Changelog content matched a sensitive secret or exfiltration pattern.",
            );
        }

        try {
            const res = await createVoicettChangelog(env, payload);
            if (res.item.status === "published") {
                const gh = await finalizePublishedChangelogWebAndGitHub(env, res.item);
                return withGitHubPublishSyncResult(res, gh);
            }
            return res;
        } catch (err) {
            mapChangelogUpstreamError(err, "create");
        }
    },
    {
        error: "changelog_create_failed",
        message: "Unable to create changelog entry.",
    },
);
