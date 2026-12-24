import { HTTPError } from "vite-hub/server";
import type { FeedbackLinkedIssue } from "../../../../shared/types/source-control";
import type { AdminFeedbackIssueCreateResponse } from "../../../../shared/types/voicett";
import { defineAdminApiHandler, readJsonObjectBody } from "../../../utils/admin-api";
import {
    checkFeedbackIssueDlp,
    getFeedbackIssueLink,
    saveFeedbackIssueLink,
} from "../../../utils/feedback-issues";
import { createRepositoryIssue, SourceControlError } from "../../../utils/source-control-client";
import { updateVoicettFeedbackStatus } from "../../../utils/voicett-client";

const MAX_TITLE_LENGTH = 256;
const MAX_BODY_LENGTH = 16_000;
const MAX_LABELS = 10;

export default defineAdminApiHandler(
    async ({ event, env, owner }): Promise<AdminFeedbackIssueCreateResponse> => {
        const body = await readJsonObjectBody(event);

        const feedbackId =
            typeof body.feedback_id === "number"
                ? Math.trunc(body.feedback_id)
                : Number(body.feedback_id);
        if (!Number.isSafeInteger(feedbackId) || feedbackId <= 0) {
            throw new HTTPError({
                status: 400,
                message: "feedback_id must be a positive integer.",
                data: {
                    error: "invalid_feedback_id",
                    message: "feedback_id must be a positive integer.",
                },
            });
        }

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

        const resolveFeedback = body.resolve_feedback === true;

        const dlpHits = checkFeedbackIssueDlp({
            event,
            env,
            feedbackId,
            title,
            body: issueBody,
            source: "admin_api",
            actorId: owner.discordId,
        });
        if (dlpHits.length > 0) {
            throw new HTTPError({
                status: 422,
                message: `Issue content matched sensitive DLP rules (${dlpHits.join(", ")}). Remove secrets or external tracking images before creating an issue.`,
                data: {
                    error: "dlp_blocked",
                    message: `Issue content matched sensitive DLP rules (${dlpHits.join(", ")}).`,
                },
            });
        }

        const existing = await getFeedbackIssueLink(env, feedbackId);
        if (existing) {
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

        let created;
        try {
            created = await createRepositoryIssue(env, {
                title,
                body: issueBody,
                labels,
            });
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

        const linkedIssue: FeedbackLinkedIssue = {
            feedback_id: feedbackId,
            repo: created.repo,
            issue_number: created.number,
            issue_url: created.url,
            issue_title: created.title,
            created_at: created.created_at,
        };

        if (!resolveFeedback) {
            await saveFeedbackIssueLink(env, linkedIssue);
            return {
                linked_issue: linkedIssue,
                already_existed: false,
                resolved_feedback: false,
            };
        }

        const [, updateRes] = await Promise.allSettled([
            saveFeedbackIssueLink(env, linkedIssue),
            updateVoicettFeedbackStatus(env, feedbackId, "resolved"),
        ]);

        if (updateRes.status === "fulfilled") {
            const feedbackUpdate = updateRes.value;
            return {
                linked_issue: linkedIssue,
                already_existed: false,
                resolved_feedback: true,
                feedback_update: {
                    ...feedbackUpdate,
                    item: {
                        ...feedbackUpdate.item,
                        linked_issue: linkedIssue,
                    },
                },
            };
        }
        return {
            linked_issue: linkedIssue,
            already_existed: false,
            resolved_feedback: false,
            resolve_warning:
                "GitHub issue was created, but resolving the feedback item failed. You can resolve it manually.",
        };
    },
    {
        error: "feedback_issue_create_failed",
        message: "Unable to create GitHub issue.",
    },
);
