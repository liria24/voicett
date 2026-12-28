import { defineHandler, HTTPError, readBody } from "vite-hub/server";

import { isRecord } from "../../../utils/env";
import {
    extractBearerToken,
    resolveGitHubActionsOidcConfig,
    verifyGitHubActionsOidcJwt,
} from "../../../utils/internal-jwt";
import { getRuntimeEnv } from "../../../utils/runtime-env";
import { notifyVoicettChangelogDraftFailure } from "../../../utils/voicett-client";

/**
 * Internal endpoint for GitHub Actions (`changelog-draft.yml`) to report a Gemini draft
 * generation failure to the official Discord review channel (no fallback draft created).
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
    const version = typeof rawBody.version === "string" ? rawBody.version.trim().slice(0, 32) : "";
    const reason = typeof rawBody.reason === "string" ? rawBody.reason.trim().slice(0, 600) : "";
    if (!reason) {
        throw new HTTPError({ status: 400, message: "reason is required." });
    }

    let workflowRunUrl =
        typeof rawBody.workflow_run_url === "string" ? rawBody.workflow_run_url.trim() : "";
    if (workflowRunUrl) {
        try {
            const parsed = new URL(workflowRunUrl);
            if (parsed.protocol !== "https:" || parsed.hostname !== "github.com") {
                workflowRunUrl = "";
            }
        } catch {
            workflowRunUrl = "";
        }
    }
    if (!workflowRunUrl && verified.runId) {
        workflowRunUrl = `https://github.com/${verified.repository}/actions/runs/${encodeURIComponent(verified.runId)}`;
    }

    return await notifyVoicettChangelogDraftFailure(env, {
        version,
        reason,
        ...(workflowRunUrl ? { workflow_run_url: workflowRunUrl } : {}),
    });
});
