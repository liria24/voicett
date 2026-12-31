import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import {
    createFeedbackIssueWorkflow,
    normalizeFeedbackIssueLabels,
} from "../../utils/feedback-issues";
import { getRequestContext } from "../../utils/runtime-env";
import { SourceControlError } from "../../utils/source-control-client";

export default defineMcpTool({
    title: "Create GitHub Issue from Feedback",
    description:
        "Create a public GitHub Issue from a Discord /feedback item via forges, persist the feedback-to-issue link in D1 to prevent duplicates, and optionally mark the feedback item as resolved. Never include user names, guild names, or raw/pseudonymous identifiers in the public issue title or body.",
    input: z.object({
        feedback_id: z
            .number()
            .int()
            .positive()
            .describe("Numeric feedback ID from list_feedback."),
        title: z.string().trim().min(1).max(256).describe("Title for the GitHub issue."),
        body: z.string().max(16_000).default("").describe("Markdown body for the GitHub issue."),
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
        const { env, waitUntil } = getRequestContext(event);

        try {
            const normalizedLabels = labels ? normalizeFeedbackIssueLabels(labels) : undefined;
            const result = await createFeedbackIssueWorkflow({
                event,
                env,
                feedbackId: feedback_id,
                title,
                body,
                labels: normalizedLabels,
                resolveFeedback: resolve_feedback,
                source: "mcp",
                actorId: caller?.discordId ?? "unknown",
                clientName: caller?.clientName ?? "unknown",
                waitUntil,
            });

            if (result.status === "dlp_blocked") {
                throw new McpToolError(
                    `Issue creation blocked by DLP rules (${result.hits.join(", ")}). Remove sensitive credentials or external tracking images first.`,
                );
            }
            if (result.status === "prompt_injection_blocked") {
                throw new McpToolError(
                    `Feedback #${feedback_id} was flagged for indirect prompt injection (${result.riskLevel}: ${result.signals.join(", ")}) and cannot be converted to a GitHub issue via MCP. Review it manually in /admin/feedback.`,
                );
            }
            if (result.status === "feedback_verification_failed") {
                throw new McpToolError(result.reason);
            }
            if (result.status === "already_linked") {
                return {
                    linked_issue: result.linkedIssue,
                    already_existed: true,
                    resolved_feedback: false,
                };
            }
            if (result.status === "in_progress") {
                throw new McpToolError(
                    `GitHub issue creation is already in progress for feedback #${feedback_id}. Please wait a moment and retry.`,
                );
            }

            return result.response;
        } catch (cause) {
            if (cause instanceof SourceControlError) {
                throw new McpToolError(cause.message, { cause });
            }
            throw cause;
        }
    },
});
