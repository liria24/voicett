import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import { checkChangelogDlp } from "../../utils/changelog-validation";
import { refreshAndPurgePublicChangelogCaches } from "../../utils/public-changelog";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { upsertVoicettChangelogBySlug, VoicettApiError } from "../../utils/voicett-client";

const SLUG_REGEX = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;

export default defineMcpTool({
    title: "Upsert Changelog Entry",
    description:
        "Create or update a voicett changelog entry idempotently by slug. Japanese fields (title_ja, summary_ja) are required; omitted optional fields use defaults on create ('feature', 'draft', notify_on_join=true) and preserve existing values on update (pass empty string explicitly to clear an optional text field).",
    input: z.object({
        slug: z
            .string()
            .trim()
            .min(1)
            .max(80)
            .regex(SLUG_REGEX, "Slug must be lowercase kebab-case (a-z, 0-9, hyphens).")
            .describe("Stable unique kebab-case identifier (e.g. '2026-12-voice-streaming')."),
        version: z
            .string()
            .trim()
            .max(32)
            .optional()
            .describe("Optional version label (e.g. 'v1.2.0'). Omit on update to keep current."),
        category: z
            .enum(["feature", "improvement", "fix", "announcement"])
            .optional()
            .describe(
                "Release note category badge (defaults to 'feature' on create; preserved when omitted on update).",
            ),
        status: z
            .enum(["draft", "published", "archived"])
            .optional()
            .describe(
                "Target status. Defaults to 'draft' when creating; preserves current status when omitted on update.",
            ),
        notify_on_join: z
            .boolean()
            .optional()
            .describe(
                "Whether to show this update inside Discord /join panels for servers with unseen updates (default true on create; preserved when omitted on update).",
            ),
        title_ja: z
            .string()
            .trim()
            .min(1)
            .max(100)
            .describe("Required natural Japanese headline for Discord & Web (no internal jargon)."),
        summary_ja: z
            .string()
            .trim()
            .min(1)
            .max(500)
            .describe(
                "Required concise Japanese summary shown in Discord /join and /changelog (1-4 short lines).",
            ),
        body_ja: z
            .string()
            .trim()
            .max(4000)
            .optional()
            .describe("Optional longer Japanese details shown on the Web /changelog page."),
        title_en: z
            .string()
            .trim()
            .max(100)
            .optional()
            .describe("Optional English headline (falls back to Japanese when omitted)."),
        summary_en: z
            .string()
            .trim()
            .max(500)
            .optional()
            .describe("Optional English summary (falls back to Japanese when omitted)."),
        body_en: z
            .string()
            .trim()
            .max(4000)
            .optional()
            .describe("Optional longer English details for Web /changelog."),
    }),
    annotations: {
        readOnlyHint: false,
        destructiveHint: false,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler(input, { event }) {
        const env = getRuntimeEnv(event);
        const dlpHits = checkChangelogDlp({
            event,
            env,
            source: "mcp",
            slugOrId: input.slug,
            fields: [
                input.title_ja,
                input.summary_ja,
                input.body_ja,
                input.title_en,
                input.summary_en,
                input.body_en,
            ],
        });
        if (dlpHits.length > 0) {
            throw new McpToolError(
                "Blocked changelog write: content matched a sensitive secret or exfiltration pattern.",
            );
        }

        try {
            const payload = {
                title_ja: input.title_ja,
                summary_ja: input.summary_ja,
                ...(input.version !== undefined ? { version: input.version } : {}),
                ...(input.category !== undefined ? { category: input.category } : {}),
                ...(input.status !== undefined ? { status: input.status } : {}),
                ...(input.notify_on_join !== undefined
                    ? { notify_on_join: input.notify_on_join }
                    : {}),
                ...(input.body_ja !== undefined ? { body_ja: input.body_ja } : {}),
                ...(input.title_en !== undefined ? { title_en: input.title_en } : {}),
                ...(input.summary_en !== undefined ? { summary_en: input.summary_en } : {}),
                ...(input.body_en !== undefined ? { body_en: input.body_en } : {}),
            };
            const res = await upsertVoicettChangelogBySlug(env, input.slug, payload);
            if (!(res.created && res.item.status !== "published")) {
                await refreshAndPurgePublicChangelogCaches(env);
            }
            return res;
        } catch (cause) {
            if (cause instanceof VoicettApiError) {
                if (cause.status === 409) {
                    throw new McpToolError("A changelog entry with this slug already exists.", {
                        cause,
                    });
                }
                if (cause.status === 400) {
                    throw new McpToolError("Invalid changelog entry fields.", { cause });
                }
                throw new McpToolError("Unable to save changelog entry right now.", { cause });
            }
            throw cause;
        }
    },
});
