import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import {
    MAX_CHANGELOG_BODY_RUNES,
    MAX_CHANGELOG_TITLE_RUNES,
    normalizeChangelogVersion,
} from "../../../shared/utils/changelog-text";
import { countCodePoints } from "../../../shared/utils/text";
import {
    finalizePublishedChangelogWebAndGitHub,
    withGitHubPublishSyncResult,
} from "../../utils/changelog-publish-sync";
import { checkChangelogDlp } from "../../utils/changelog-validation";
import { withMcpVoicettError } from "../../utils/mcp-errors";
import { refreshAndPurgePublicChangelogCaches } from "../../utils/public-changelog";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { upsertVoicettChangelogBySlug } from "../../utils/voicett-client";

const CATEGORY_ENUM = z.enum(["feature", "improvement", "fix", "announcement"]);

const maxTitleRunes = (v: string) => countCodePoints(v) <= MAX_CHANGELOG_TITLE_RUNES;
const maxBodyRunes = (v: string) => countCodePoints(v) <= MAX_CHANGELOG_BODY_RUNES;

export default defineMcpTool({
    title: "Upsert Changelog Entry",
    description:
        "Create or update a voicett changelog entry idempotently by Pride Versioning tag (slug === version, e.g. 'v1.0.0'). Japanese fields (title_ja, body_ja) are required; the first lead paragraph of body is automatically extracted for Discord /join and Atom summaries. Omitted optional fields use defaults on create (['feature'], 'draft', notify_on_join=true) and preserve existing values on update.",
    input: z.object({
        version: z
            .string()
            .trim()
            .min(5)
            .max(32)
            .refine((v) => normalizeChangelogVersion(v) !== null, {
                message: "Version must follow Pride Versioning format vX.Y.Z (e.g. 'v1.0.0').",
            })
            .describe(
                "Pride Versioning release identifier (e.g. 'v1.0.0'); also used as slug and Git tag.",
            ),
        categories: z
            .array(CATEGORY_ENUM)
            .min(1)
            .max(4)
            .optional()
            .describe(
                "One or more release note category tags (defaults to ['feature'] on create; preserved when omitted on update).",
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
                "Whether to show this update inside Discord /join collapsible notice for servers with unseen updates (default true on create; preserved when omitted on update).",
            ),
        title_ja: z
            .string()
            .trim()
            .min(1)
            .refine(maxTitleRunes, {
                message: `title_ja must be at most ${MAX_CHANGELOG_TITLE_RUNES} characters.`,
            })
            .describe("Required natural Japanese headline for Discord & Web (no internal jargon)."),
        body_ja: z
            .string()
            .trim()
            .min(1)
            .refine(maxBodyRunes, {
                message: `body_ja must be at most ${MAX_CHANGELOG_BODY_RUNES} characters.`,
            })
            .describe(
                "Required structured Japanese Markdown release notes. Start with a concise 1-2 sentence lead paragraph (auto-extracted for Discord /join and Atom summary) followed by sections/bullets.",
            ),
        title_en: z
            .string()
            .trim()
            .refine(maxTitleRunes, {
                message: `title_en must be at most ${MAX_CHANGELOG_TITLE_RUNES} characters.`,
            })
            .optional()
            .describe("Optional natural English headline."),
        body_en: z
            .string()
            .trim()
            .refine(maxBodyRunes, {
                message: `body_en must be at most ${MAX_CHANGELOG_BODY_RUNES} characters.`,
            })
            .optional()
            .describe("Optional structured English Markdown release notes."),
        git_from_ref: z
            .string()
            .trim()
            .max(128)
            .optional()
            .describe(
                "Optional starting Git ref/tag used to build GitHub Full Changelog compare link.",
            ),
        git_to_sha: z
            .string()
            .trim()
            .max(40)
            .optional()
            .describe("Optional target commit SHA for tagging GitHub Release."),
        notify_review: z
            .boolean()
            .optional()
            .describe(
                "When true and status is draft, post/update the review card in the official Discord review channel.",
            ),
    }),
    annotations: {
        readOnlyHint: false,
        destructiveHint: false,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler(input, { event, caller }) {
        const env = getRuntimeEnv(event);
        const version = normalizeChangelogVersion(input.version);
        if (!version) {
            throw new McpToolError("Version must follow Pride Versioning format vX.Y.Z.");
        }

        const dlpHits = checkChangelogDlp({
            event,
            env,
            source: "mcp",
            slugOrId: version,
            actorId: caller?.discordId,
            fields: [input.title_ja, input.body_ja, input.title_en, input.body_en],
        });
        if (dlpHits.length > 0) {
            throw new McpToolError(
                "Blocked changelog write: content matched a sensitive secret or exfiltration pattern.",
            );
        }

        return withMcpVoicettError(
            async () => {
                const payload = {
                    title_ja: input.title_ja,
                    body_ja: input.body_ja,
                    ...(input.categories !== undefined ? { categories: input.categories } : {}),
                    ...(input.status !== undefined ? { status: input.status } : {}),
                    ...(input.notify_on_join !== undefined
                        ? { notify_on_join: input.notify_on_join }
                        : {}),
                    ...(input.title_en !== undefined ? { title_en: input.title_en } : {}),
                    ...(input.body_en !== undefined ? { body_en: input.body_en } : {}),
                    ...(input.git_from_ref !== undefined
                        ? { git_from_ref: input.git_from_ref }
                        : {}),
                    ...(input.git_to_sha !== undefined ? { git_to_sha: input.git_to_sha } : {}),
                    ...(input.notify_review === true ? { notify_review: true } : {}),
                };
                const res = await upsertVoicettChangelogBySlug(env, version, payload);
                if (res.transitioned_to_published === true) {
                    const gh = await finalizePublishedChangelogWebAndGitHub(env, res.item);
                    return withGitHubPublishSyncResult(res, gh);
                }
                if (!(res.created && res.item.status !== "published")) {
                    await refreshAndPurgePublicChangelogCaches(env);
                }
                return res;
            },
            "Unable to save changelog entry right now.",
            {
                409: "A changelog entry with this version already exists.",
                400: "Invalid changelog entry fields.",
            },
        );
    },
});
