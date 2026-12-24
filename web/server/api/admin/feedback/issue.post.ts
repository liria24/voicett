import { HTTPError } from "vite-hub/server";

import type { AdminFeedbackIssueCreateResponse } from "../../../../shared/types/voicett";
import {
    defineAdminApiHandler,
    readJsonObjectBody,
    requirePositiveSafeInt,
} from "../../../utils/admin-api";
import { createFeedbackIssueWorkflow } from "../../../utils/feedback-issues";
import { SourceControlError } from "../../../utils/source-control-client";

const MAX_TITLE_LENGTH = 256;
const MAX_BODY_LENGTH = 16_000;
const MAX_LABELS = 10;

export default defineAdminApiHandler(
    async ({ event, env, owner, waitUntil }): Promise<AdminFeedbackIssueCreateResponse> => {
        const body = await readJsonObjectBody(event);

        const feedbackId = requirePositiveSafeInt(
            body.feedback_id,
            "invalid_feedback_id",
            "feedback_id must be a positive integer.",
        );

        const title = typeof body.title === "string" ? body.title.trim() : "";
        if (!title || title.length > MAX_TITLE_LENGTH) {
            throw new HTTPError({
                status: 400,
                message: `Issue title must be between 1 and ${MAX_TITLE_LENGTH} characters.`,
                data: {
                    error: "invalid_title",
                    message: `Issue title must be between 1 and ${MAX_TITLE_LENGTH} characters.`,
                },
            });
        }

        const issueBody = typeof body.body === "string" ? body.body : "";
        if (issueBody.length > MAX_BODY_LENGTH) {
            throw new HTTPError({
                status: 400,
                message: `Issue body must be at most ${MAX_BODY_LENGTH} characters.`,
                data: {
                    error: "invalid_body_length",
                    message: `Issue body must be at most ${MAX_BODY_LENGTH} characters.`,
                },
            });
        }

        const labels: string[] = [];
        if (Array.isArray(body.labels)) {
            for (const entry of body.labels) {
                if (typeof entry === "string") {
                    const cleaned = entry.trim();
                    if (cleaned.length > 0 && cleaned.length <= 50 && !labels.includes(cleaned)) {
                        labels.push(cleaned);
                    }
                }
                if (labels.length >= MAX_LABELS) {
                    break;
                }
            }
        }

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
                throw new HTTPError({
                    status: 422,
                    message: `Issue content matched sensitive DLP rules (${result.hits.join(", ")}). Remove secrets or external tracking images before creating an issue.`,
                    data: {
                        error: "dlp_blocked",
                        message: `Issue content matched sensitive DLP rules (${result.hits.join(", ")}).`,
                    },
                });
            }
            if (result.status === "already_linked") {
                const existing = result.linkedIssue;
                throw new HTTPError({
                    status: 409,
                    message: `Feedback #${feedbackId} is already linked to issue #${existing.issue_number}.`,
                    data: {
                        error: "issue_already_exists",
                        message: `Feedback #${feedbackId} is already linked to issue #${existing.issue_number}.`,
                        linked_issue: existing,
                    },
                });
            }
            if (result.status === "in_progress") {
                throw new HTTPError({
                    status: 409,
                    message: `GitHub issue creation is already in progress for feedback #${feedbackId}. Please wait a moment and retry.`,
                    data: {
                        error: "issue_creation_in_progress",
                        message: `GitHub issue creation is already in progress for feedback #${feedbackId}. Please wait a moment and retry.`,
                    },
                });
            }

            return result.response;
        } catch (err) {
            if (err instanceof SourceControlError) {
                throw new HTTPError({
                    status: err.status,
                    message: err.message,
                    data: {
                        error: err.code,
                        message: err.message,
                    },
                });
            }
            throw err;
        }
    },
    {
        error: "feedback_issue_create_failed",
        message: "Unable to create GitHub issue.",
    },
);
