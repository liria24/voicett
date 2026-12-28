import { defineHandler, HTTPError, readBody } from "vite-hub/server";

import { normalizeChangelogVersion } from "../../../../shared/utils/changelog-text";
import { finalizePublishedChangelogWebAndGitHub } from "../../../utils/changelog-publish-sync";
import { isRecord, readEnvString } from "../../../utils/env";
import { extractBearerToken, verifyBotSyncEs256Jwt } from "../../../utils/internal-jwt";
import { refreshAndPurgePublicChangelogCaches } from "../../../utils/public-changelog";
import { getRuntimeEnv } from "../../../utils/runtime-env";
import { fetchVoicettChangelog } from "../../../utils/voicett-client";

/**
 * Internal endpoint called by the Go voicett Bot immediately after an owner publishes a draft
 * from the official Discord review channel. Authenticated via short-lived ES256 JWT.
 * Refreshes D1/Edge `/changelog` + Atom caches and creates/publishes the GitHub Release.
 */
export default defineHandler(async (event) => {
    const env = getRuntimeEnv(event);
    const publicKeyPem = readEnvString(env, "BOT_SYNC_PUBLIC_KEY");
    if (!publicKeyPem) {
        throw new HTTPError({
            status: 503,
            message: "BOT_SYNC_PUBLIC_KEY is not configured.",
        });
    }

    const token = extractBearerToken(event.req.headers);
    if (!token) {
        throw new HTTPError({ status: 401, message: "Missing Bearer token." });
    }
    const verified = await verifyBotSyncEs256Jwt(token, publicKeyPem, {
        expectedSubject: "changelog-post-publish",
    });
    if (!verified.ok) {
        throw new HTTPError({
            status: 403,
            message: `Bot sync token rejected (${verified.reason}).`,
        });
    }

    const rawBody: unknown = await readBody(event);
    if (!isRecord(rawBody)) {
        throw new HTTPError({ status: 400, message: "Request body must be a JSON object." });
    }
    const entryId =
        typeof rawBody.entry_id === "number" &&
        Number.isSafeInteger(rawBody.entry_id) &&
        rawBody.entry_id > 0
            ? rawBody.entry_id
            : 0;
    const version = normalizeChangelogVersion(rawBody.version);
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
