import { HTTPError } from "vite-hub/server";
import type { FeedbackLinkedIssue } from "../../../../shared/types/source-control";
import type { AdminFeedbackIssueCreateResponse } from "../../../../shared/types/voicett";
import {
    defineAdminApiHandler,
    parsePositiveSafeInt,
    readJsonObjectBody,
} from "../../../utils/admin-api";
import {
    checkFeedbackIssueDlp,
    commitFeedbackIssueReservation,
    releaseFeedbackIssueReservation,
    reserveFeedbackIssueCreation,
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

        const feedbackId = parsePositiveSafeInt(body.feedback_id);
        if (feedbackId === null) {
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

        const reservation = await reserveFeedbackIssueCreation(env, feedbackId);
        if (reservation.status === "already_linked") {
            const existing = reservation.linkedIssue;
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
        if (reservation.status === "in_progress") {
            throw new HTTPError({
                status: 409,
                message: `GitHub issue creation is already in progress for feedback #${feedbackId}. Please wait a moment and retry.`,
                data: {
                    error: "issue_creation_in_progress",
                    message: `GitHub issue creation is already in progress for feedback #${feedbackId}. Please wait a moment and retry.`,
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
            if (reservation.status === "reserved") {
                await releaseFeedbackIssueReservation(env, feedbackId);
            }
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

        const persistLink = () =>
            reservation.status === "reserved"
                ? commitFeedbackIssueReservation(env, linkedIssue)
                : saveFeedbackIssueLink(env, linkedIssue);

        const linkSaveWarning =
            "GitHub issue was created, but persisting the feedback-to-issue link in D1 failed. Avoid retrying immediately to prevent duplicate issues.";

        if (!resolveFeedback) {
            const linkSaved = await persistLink();
            if (!linkSaved) {
                console.error("[feedback-issue] failed to persist feedback-to-issue link", {
                    feedbackId,
                    repo: linkedIssue.repo,
                    issueNumber: linkedIssue.issue_number,
                });
            }
            return {
                linked_issue: linkedIssue,
                already_existed: false,
                resolved_feedback: false,
                link_saved: linkSaved,
                ...(!linkSaved ? { link_save_warning: linkSaveWarning } : {}),
            };
        }

        const [saveRes, updateRes] = await Promise.allSettled([
            persistLink(),
            updateVoicettFeedbackStatus(env, feedbackId, "resolved"),
        ]);
        const linkSaved = saveRes.status === "fulfilled" && saveRes.value === true;
        if (!linkSaved) {
            console.error("[feedback-issue] failed to persist feedback-to-issue link", {
                feedbackId,
                repo: linkedIssue.repo,
                issueNumber: linkedIssue.issue_number,
                error: saveRes.status === "rejected" ? saveRes.reason : "write_returned_false",
            });
        }

        if (updateRes.status === "fulfilled") {
            const feedbackUpdate = updateRes.value;
            return {
                linked_issue: linkedIssue,
                already_existed: false,
                resolved_feedback: true,
                link_saved: linkSaved,
                ...(!linkSaved ? { link_save_warning: linkSaveWarning } : {}),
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
            link_saved: linkSaved,
            ...(!linkSaved ? { link_save_warning: linkSaveWarning } : {}),
            resolve_warning:
                "GitHub issue was created, but resolving the feedback item failed. You can resolve it manually.",
        };
    },
    {
        error: "feedback_issue_create_failed",
        message: "Unable to create GitHub issue.",
    },
);
