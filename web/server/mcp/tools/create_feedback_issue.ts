import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";
import type { FeedbackLinkedIssue } from "../../../shared/types/source-control";
import {
    checkFeedbackIssueDlp,
    commitFeedbackIssueReservation,
    releaseFeedbackIssueReservation,
    reserveFeedbackIssueCreation,
    saveFeedbackIssueLink,
} from "../../utils/feedback-issues";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { createRepositoryIssue, SourceControlError } from "../../utils/source-control-client";
import { updateVoicettFeedbackStatus } from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Create GitHub Issue from Feedback",
    description:
        "Create a GitHub Issue from a Discord /feedback item via forges, persist the feedback-to-issue link in D1 to prevent duplicates, and optionally mark the feedback item as resolved.",
    input: z.object({
        feedback_id: z
            .number()
            .int()
            .positive()
            .describe("Numeric feedback ID from list_feedback."),
        title: z
            .string()
            .trim()
            .min(1)
            .max(256)
            .describe("Title for the GitHub issue."),
        body: z
            .string()
            .max(16_000)
            .default("")
            .describe("Markdown body for the GitHub issue."),
        labels: z
            .array(z.string().trim().min(1).max(50))
            .max(10)
            .optional()
            .describe("Optional GitHub label names to apply to the issue."),
        resolve_feedback: z
            .boolean()
            .default(false)
            .describe("Whether to mark the feedback item as resolved after creating the issue."),
    }),
    annotations: {
        readOnlyHint: false,
        destructiveHint: false,
        idempotentHint: true,
        openWorldHint: true,
    },
    async handler({ feedback_id, title, body, labels, resolve_feedback }, { event, caller }) {
        const env = getRuntimeEnv(event);

        const dlpHits = checkFeedbackIssueDlp({
            event,
            env,
            feedbackId: feedback_id,
            title,
            body,
            source: "mcp",
            actorId: caller?.discordId ?? "unknown",
            clientName: caller?.clientName ?? "unknown",
        });
        if (dlpHits.length > 0) {
            throw new McpToolError(
                `Issue creation blocked by DLP rules (${dlpHits.join(", ")}). Remove sensitive credentials or external tracking images first.`,
            );
        }

        const reservation = await reserveFeedbackIssueCreation(env, feedback_id);
        if (reservation.status === "already_linked") {
            return {
                linked_issue: reservation.linkedIssue,
                already_existed: true,
                resolved_feedback: false,
            };
        }
        if (reservation.status === "in_progress") {
            throw new McpToolError(
                `GitHub issue creation is already in progress for feedback #${feedback_id}. Please wait a moment and retry.`,
            );
        }

        let created;
        try {
            created = await createRepositoryIssue(env, { title, body, labels });
        } catch (cause) {
            if (reservation.status === "reserved") {
                await releaseFeedbackIssueReservation(env, feedback_id);
            }
            if (cause instanceof SourceControlError) {
                throw new McpToolError(cause.message, { cause });
            }
            throw cause;
        }

        const linkedIssue: FeedbackLinkedIssue = {
            feedback_id,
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

        if (!resolve_feedback) {
            const linkSaved = await persistLink();
            if (!linkSaved) {
                console.error("[mcp:create_feedback_issue] failed to persist feedback-to-issue link", {
                    feedbackId: feedback_id,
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
            updateVoicettFeedbackStatus(env, feedback_id, "resolved"),
        ]);
        const linkSaved = saveRes.status === "fulfilled" && saveRes.value === true;
        if (!linkSaved) {
            console.error("[mcp:create_feedback_issue] failed to persist feedback-to-issue link", {
                feedbackId: feedback_id,
                repo: linkedIssue.repo,
                issueNumber: linkedIssue.issue_number,
                error: saveRes.status === "rejected" ? saveRes.reason : "write_returned_false",
            });
        }

        if (updateRes.status === "fulfilled") {
            return {
                linked_issue: linkedIssue,
                already_existed: false,
                resolved_feedback: true,
                link_saved: linkSaved,
                ...(!linkSaved ? { link_save_warning: linkSaveWarning } : {}),
                feedback_update: updateRes.value,
            };
        }
        return {
            linked_issue: linkedIssue,
            already_existed: false,
            resolved_feedback: false,
            link_saved: linkSaved,
            ...(!linkSaved ? { link_save_warning: linkSaveWarning } : {}),
            resolve_warning:
                "GitHub issue was created, but resolving the feedback item failed.",
        };
    },
});
