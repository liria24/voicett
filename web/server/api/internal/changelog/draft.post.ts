import { defineHandler, HTTPError } from "vite-hub/server";

import {
    checkChangelogDlp,
    mapChangelogUpstreamError,
    parseChangelogCreateBody,
} from "../../../utils/changelog-validation";
import { requireGitHubActionsOidcRequest } from "../../../utils/internal-jwt";
import { upsertVoicettChangelogBySlug } from "../../../utils/voicett-client";

/**
 * Internal endpoint for GitHub Actions (`changelog-draft.yml`) to save a Gemini-generated
 * draft release note into voicett.db and notify the official Discord review channel.
 * Authenticated exclusively via GitHub Actions RS256 OIDC JWT (no static tokens).
 */
export default defineHandler(async (event) => {
    const { env, verified, body } = await requireGitHubActionsOidcRequest(event);

    // Force automated AI drafts into draft status (never auto-publish from CI).
    const payload = parseChangelogCreateBody({
        ...body,
        status: "draft",
        notify_review: true,
    });

    const dlpHits = checkChangelogDlp({
        event,
        env,
        source: "gha_oidc",
        slugOrId: payload.version,
        actorId: `gha:${verified.actor}`,
        fields: [payload.title_ja, payload.body_ja, payload.title_en, payload.body_en],
    });
    if (dlpHits.length > 0) {
        throw new HTTPError({
            status: 400,
            message: "Generated draft matched sensitive secret or exfiltration patterns.",
            data: { error: "dlp_blocked", rules: dlpHits },
        });
    }

    try {
        return await upsertVoicettChangelogBySlug(env, payload.version, {
            categories: payload.categories,
            status: "draft",
            notify_on_join: payload.notify_on_join ?? true,
            title_ja: payload.title_ja,
            body_ja: payload.body_ja,
            title_en: payload.title_en ?? "",
            body_en: payload.body_en ?? "",
            git_from_ref: payload.git_from_ref,
            git_to_sha: payload.git_to_sha ?? (verified.sha || undefined),
            notify_review: true,
            reject_if_published: true,
        });
    } catch (err) {
        mapChangelogUpstreamError(err, "create");
    }
});
