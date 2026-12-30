import { HTTPError } from "vite-hub/server";

import type { AdminFeedbackIssueCreateResponse } from "../../../../shared/types/voicett";
import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
    requirePositiveSafeInt,
} from "../../../utils/admin-api";
import {
    createFeedbackIssueWorkflow,
    FEEDBACK_ISSUE_MAX_BODY_LENGTH,
    FEEDBACK_ISSUE_MAX_TITLE_LENGTH,
    normalizeFeedbackIssueLabels,
} from "../../../utils/feedback-issues";
import { SourceControlError } from "../../../utils/source-control-client";

export default defineAdminApiHandler(
    async ({ event, env, owner, waitUntil }): Promise<AdminFeedbackIssueCreateResponse> => {
        const body = await readJsonObjectBody(event);

        const feedbackId = requirePositiveSafeInt(
            body.feedback_id,
            "invalid_feedback_id",
            "feedback_id must be a positive integer.",
        );

        const title = typeof body.title === "string" ? body.title.trim() : "";
        if (!title || title.length > FEEDBACK_ISSUE_MAX_TITLE_LENGTH) {
            throw createAdminHttpError(
                400,
                "invalid_title",
                `Issue title must be between 1 and ${FEEDBACK_ISSUE_MAX_TITLE_LENGTH} characters.`,
            );
        }

        const issueBody = typeof body.body === "string" ? body.body : "";
        if (issueBody.length > FEEDBACK_ISSUE_MAX_BODY_LENGTH) {
            throw createAdminHttpError(
                400,
                "invalid_body_length",
                `Issue body must be at most ${FEEDBACK_ISSUE_MAX_BODY_LENGTH} characters.`,
            );
        }

        const labels = normalizeFeedbackIssueLabels(body.labels);

        try {
            const result = await createFeedbackIssueWorkflow({
                event,
                env,
                feedbackId,
                title,
                body: issueBody,
                labels,
                resolveFeedback: body.resolve_feedback === true,
                source: "admin_api",
                actorId: owner.discordId,
                waitUntil,
            });

            if (result.status === "dlp_blocked") {
                const hits = result.hits.join(", ");
                throw new HTTPError({
                    status: 422,
                    message: `Issue content matched sensitive DLP rules (${hits}). Remove secrets or external tracking images before creating an issue.`,
                    data: {
                        error: "dlp_blocked",
                        message: `Issue content matched sensitive DLP rules (${hits}).`,
                    },
                });
            }
            if (result.status === "prompt_injection_blocked") {
                throw createAdminHttpError(
                    422,
                    "prompt_injection_blocked",
                    `Feedback #${feedbackId} was flagged for indirect prompt injection (${result.signals.join(", ")}).`,
                );
            }
            if (result.status === "feedback_verification_failed") {
                throw createAdminHttpError(503, "feedback_verification_failed", result.reason);
            }
            if (result.status === "already_linked") {
                const existing = result.linkedIssue;
                throw createAdminHttpError(
                    409,
                    "issue_already_exists",
                    `Feedback #${feedbackId} is already linked to issue #${existing.issue_number}.`,
                    { linked_issue: existing },
                );
            }
            if (result.status === "in_progress") {
                throw createAdminHttpError(
                    409,
                    "issue_creation_in_progress",
                    `GitHub issue creation is already in progress for feedback #${feedbackId}. Please wait a moment and retry.`,
                );
            }

            return result.response;
        } catch (err) {
            if (err instanceof SourceControlError) {
                throw createAdminHttpError(err.status, err.code, err.message);
            }
            throw err;
        }
    },
    {
        error: "feedback_issue_create_failed",
        message: "Unable to create GitHub issue.",
    },
);
