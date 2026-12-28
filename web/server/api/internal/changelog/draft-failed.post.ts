import { defineHandler, HTTPError } from "vite-hub/server";

import { requireGitHubActionsOidcRequest } from "../../../utils/internal-jwt";
import { notifyVoicettChangelogDraftFailure } from "../../../utils/voicett-client";

/**
 * Internal endpoint for GitHub Actions (`changelog-draft.yml`) to report a Gemini draft
 * generation failure to the official Discord review channel (no fallback draft created).
 */
export default defineHandler(async (event) => {
    const { env, verified, body } = await requireGitHubActionsOidcRequest(event);
    const version = typeof body.version === "string" ? body.version.trim().slice(0, 32) : "";
    const reason = typeof body.reason === "string" ? body.reason.trim().slice(0, 600) : "";
    if (!reason) {
        throw new HTTPError({ status: 400, message: "reason is required." });
    }

    let workflowRunUrl =
        typeof body.workflow_run_url === "string" ? body.workflow_run_url.trim() : "";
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
