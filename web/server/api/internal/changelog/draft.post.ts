import { defineHandler, HTTPError, readBody } from "vite-hub/server";

import {
    checkChangelogDlp,
    mapChangelogUpstreamError,
    parseChangelogCreateBody,
} from "../../../utils/changelog-validation";
import { isRecord } from "../../../utils/env";
import {
    extractBearerToken,
    resolveGitHubActionsOidcConfig,
    verifyGitHubActionsOidcJwt,
} from "../../../utils/internal-jwt";
import { getRuntimeEnv } from "../../../utils/runtime-env";
import { upsertVoicettChangelogBySlug } from "../../../utils/voicett-client";

/**
 * Internal endpoint for GitHub Actions (`changelog-draft.yml`) to save a Gemini-generated
 * draft release note into voicett.db and notify the official Discord review channel.
 * Authenticated exclusively via GitHub Actions RS256 OIDC JWT (no static tokens).
 */
export default defineHandler(async (event) => {
    const env = getRuntimeEnv(event);
    const oidcConfig = resolveGitHubActionsOidcConfig(env);
    if (!oidcConfig) {
        throw new HTTPError({
            status: 503,
            message: "GitHub Actions OIDC verification is not configured.",
        });
    }

    const token = extractBearerToken(event.req.headers);
    if (!token) {
        throw new HTTPError({ status: 401, message: "Missing OIDC Bearer token." });
    }
    const verified = await verifyGitHubActionsOidcJwt(token, oidcConfig);
    if (!verified.ok) {
        throw new HTTPError({
            status: 403,
            message: `OIDC token rejected (${verified.reason}).`,
        });
    }

    const rawBody: unknown = await readBody(event);
    if (!isRecord(rawBody)) {
        throw new HTTPError({ status: 400, message: "Request body must be a JSON object." });
    }

    // Force automated AI drafts into draft status (never auto-publish from CI).
    const payload = parseChangelogCreateBody({
        ...rawBody,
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
