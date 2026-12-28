import { HTTPError } from "vite-hub/server";
import type { H3Event } from "vite-hub/server";

import type {
    ChangelogCategory,
    ChangelogPatchPayload,
    ChangelogStatus,
    ChangelogUpsertPayload,
} from "../../shared/types/voicett";
import {
    countCodePoints,
    MAX_CHANGELOG_BODY_RUNES,
    MAX_CHANGELOG_TITLE_RUNES,
    normalizeChangelogCategories,
    normalizeChangelogVersion,
} from "../../shared/utils/changelog-text";
import { detectSensitiveSecretPatterns } from "../../shared/utils/prompt-injection";
import type { EnvRecord } from "./env";
import { scheduleSecurityIncident } from "./security-store";
import { normalizeChangelogStatus, VoicettApiError } from "./voicett-client";

const GIT_SHA_RE = /^[0-9a-fA-F]{7,40}$/;

function badRequest(code: string, message: string): never {
    throw new HTTPError({
        status: 400,
        message,
        data: { error: code, message },
    });
}

function readOptionalString(
    body: Record<string, unknown>,
    key: string,
    maxLen: number,
): string | undefined {
    if (!(key in body) || body[key] === undefined) {
        return undefined;
    }
    if (typeof body[key] !== "string") {
        badRequest("invalid_field", `${key} must be a string.`);
    }
    const val = body[key].trim();
    if (countCodePoints(val) > maxLen) {
        badRequest("field_too_long", `${key} must be at most ${maxLen} characters.`);
    }
    return val;
}

export function validateVersionOrThrow(raw: unknown): string {
    const norm = normalizeChangelogVersion(raw);
    if (!norm) {
        badRequest(
            "invalid_version",
            "Version must follow Pride Versioning format vX.Y.Z (for example v1.0.0).",
        );
    }
    return norm;
}

/**
 * Alias for validateVersionOrThrow because slug is always identical to version.
 */
export function validateSlugOrThrow(raw: unknown): string {
    return validateVersionOrThrow(raw);
}

function parseCategoriesField(
    body: Record<string, unknown>,
    requiredDefault: boolean,
): ChangelogCategory[] | undefined {
    if (!("categories" in body) || body.categories === undefined) {
        return requiredDefault ? ["feature"] : undefined;
    }
    const parsed = normalizeChangelogCategories(body.categories);
    if (!parsed) {
        badRequest(
            "invalid_categories",
            "Categories must be a non-empty array of feature, improvement, fix, or announcement.",
        );
    }
    return parsed;
}

export function parseChangelogCreateBody(body: Record<string, unknown>): ChangelogUpsertPayload {
    const rawVersion = body.version ?? body.slug;
    const version = validateVersionOrThrow(rawVersion);
    if (body.slug !== undefined && body.version !== undefined) {
        const slugNorm = validateVersionOrThrow(body.slug);
        if (slugNorm !== version) {
            badRequest("version_slug_mismatch", "Slug must match version.");
        }
    }

    const titleJa = readOptionalString(body, "title_ja", MAX_CHANGELOG_TITLE_RUNES);
    if (!titleJa) {
        badRequest("invalid_title_ja", "Japanese title (title_ja) is required.");
    }
    const bodyJa = readOptionalString(body, "body_ja", MAX_CHANGELOG_BODY_RUNES);
    if (!bodyJa) {
        badRequest("invalid_body_ja", "Japanese release notes (body_ja) are required.");
    }

    const categories = parseCategoriesField(body, true) ?? ["feature"];

    let status: ChangelogStatus = "draft";
    if ("status" in body && body.status !== undefined) {
        if (typeof body.status !== "string") {
            badRequest("invalid_status", "Status must be draft, published, or archived.");
        }
        if (body.status.trim() !== "") {
            const parsed = normalizeChangelogStatus(body.status);
            if (!parsed) {
                badRequest("invalid_status", "Status must be draft, published, or archived.");
            }
            status = parsed;
        }
    }

    let notifyOnJoin: boolean | undefined;
    if ("notify_on_join" in body && body.notify_on_join !== undefined) {
        if (typeof body.notify_on_join !== "boolean") {
            badRequest("invalid_notify_on_join", "notify_on_join must be a boolean.");
        }
        notifyOnJoin = body.notify_on_join;
    }

    const gitFromRef = readOptionalString(body, "git_from_ref", 128);
    const gitToSha = readOptionalString(body, "git_to_sha", 40);
    if (gitToSha && !GIT_SHA_RE.test(gitToSha)) {
        badRequest("invalid_git_to_sha", "git_to_sha must be a 7..40 character hex commit hash.");
    }

    return {
        slug: version,
        version,
        categories,
        status,
        ...(notifyOnJoin !== undefined ? { notify_on_join: notifyOnJoin } : {}),
        title_ja: titleJa,
        body_ja: bodyJa,
        title_en: readOptionalString(body, "title_en", MAX_CHANGELOG_TITLE_RUNES) ?? "",
        body_en: readOptionalString(body, "body_en", MAX_CHANGELOG_BODY_RUNES) ?? "",
        ...(gitFromRef ? { git_from_ref: gitFromRef } : {}),
        ...(gitToSha ? { git_to_sha: gitToSha.toLowerCase() } : {}),
        ...(body.notify_review === true ? { notify_review: true } : {}),
    };
}

export function parseChangelogPatchBody(body: Record<string, unknown>): ChangelogPatchPayload {
    const patch: ChangelogPatchPayload = {};

    if (
        ("version" in body && body.version !== undefined) ||
        ("slug" in body && body.slug !== undefined)
    ) {
        const version = validateVersionOrThrow(body.version ?? body.slug);
        if (body.slug !== undefined && body.version !== undefined) {
            const slugNorm = validateVersionOrThrow(body.slug);
            if (slugNorm !== version) {
                badRequest("version_slug_mismatch", "Slug must match version.");
            }
        }
        patch.version = version;
        patch.slug = version;
    }

    const categories = parseCategoriesField(body, false);
    if (categories !== undefined) {
        patch.categories = categories;
    }

    if ("status" in body && body.status !== undefined) {
        const parsed =
            typeof body.status === "string" ? normalizeChangelogStatus(body.status) : null;
        if (!parsed) {
            badRequest("invalid_status", "Status must be draft, published, or archived.");
        }
        patch.status = parsed;
    }
    if ("notify_on_join" in body && body.notify_on_join !== undefined) {
        if (typeof body.notify_on_join !== "boolean") {
            badRequest("invalid_notify_on_join", "notify_on_join must be a boolean.");
        }
        patch.notify_on_join = body.notify_on_join;
    }

    const titleJa = readOptionalString(body, "title_ja", MAX_CHANGELOG_TITLE_RUNES);
    if (titleJa !== undefined) {
        if (!titleJa) {
            badRequest("invalid_title_ja", "Japanese title (title_ja) cannot be empty.");
        }
        patch.title_ja = titleJa;
    }
    const bodyJa = readOptionalString(body, "body_ja", MAX_CHANGELOG_BODY_RUNES);
    if (bodyJa !== undefined) {
        if (!bodyJa) {
            badRequest("invalid_body_ja", "Japanese release notes (body_ja) cannot be empty.");
        }
        patch.body_ja = bodyJa;
    }
    const titleEn = readOptionalString(body, "title_en", MAX_CHANGELOG_TITLE_RUNES);
    if (titleEn !== undefined) {
        patch.title_en = titleEn;
    }
    const bodyEn = readOptionalString(body, "body_en", MAX_CHANGELOG_BODY_RUNES);
    if (bodyEn !== undefined) {
        patch.body_en = bodyEn;
    }
    const gitFromRef = readOptionalString(body, "git_from_ref", 128);
    if (gitFromRef !== undefined) {
        patch.git_from_ref = gitFromRef;
    }
    const gitToSha = readOptionalString(body, "git_to_sha", 40);
    if (gitToSha !== undefined) {
        if (gitToSha && !GIT_SHA_RE.test(gitToSha)) {
            badRequest(
                "invalid_git_to_sha",
                "git_to_sha must be a 7..40 character hex commit hash.",
            );
        }
        patch.git_to_sha = gitToSha.toLowerCase();
    }

    if (Object.keys(patch).length === 0) {
        badRequest("empty_patch", "At least one changelog field must be provided.");
    }
    return patch;
}

export function checkChangelogDlp(params: {
    event?: H3Event;
    env: EnvRecord;
    source: "admin_api" | "mcp" | "gha_oidc";
    slugOrId: string;
    actorId?: string;
    fields: readonly (string | undefined)[];
}): string[] {
    const hits = detectSensitiveSecretPatterns(...params.fields);
    if (hits.length === 0) {
        return hits;
    }
    const secSource = params.source === "gha_oidc" ? "admin_api" : params.source;
    const label =
        params.source === "mcp" ? "MCP " : params.source === "gha_oidc" ? "GitHub Actions " : "";
    scheduleSecurityIncident(
        params.event,
        params.env,
        {
            fingerprint: `dlp:${params.source}:changelog:${params.slugOrId}`,
            category: "prompt_injection",
            severity: "high",
            title: `Blocked ${label}changelog write containing sensitive pattern (${params.slugOrId})`,
            description: `Outbound changelog write for ${params.slugOrId} was blocked by DLP rules (${hits.join(", ")}).`,
            evidence: {
                target: params.slugOrId,
                matched_rules: hits.join(", "),
                source: params.source,
                ...(params.actorId ? { actor: params.actorId } : {}),
            },
        },
        {
            source: secSource,
            eventType: "dlp_changelog_blocked",
            actorId: params.actorId,
            path:
                params.source === "mcp"
                    ? "mcp:upsert_changelog"
                    : params.source === "gha_oidc"
                      ? "/api/internal/changelog/draft"
                      : "/api/admin/changelog",
            summary: `Blocked changelog write (${params.slugOrId}): ${hits.join(", ")}`,
            metadata: { target: params.slugOrId, rules: hits },
            alwaysRecordEvent: true,
        },
    );
    return hits;
}

export function mapChangelogUpstreamError(
    err: unknown,
    action: "create" | "update" | "delete" | "sync",
): never {
    if (err instanceof VoicettApiError) {
        if (err.status === 409) {
            throw new HTTPError({
                status: 409,
                message:
                    "A changelog entry for this version already exists or is already published.",
                data: {
                    error: "version_conflict",
                    message:
                        "A changelog entry for this version already exists or is already published.",
                },
            });
        }
        if (err.status === 404) {
            throw new HTTPError({
                status: 404,
                message: "Changelog entry was not found.",
                data: {
                    error: "not_found",
                    message: "Changelog entry was not found.",
                },
            });
        }
        if (err.status === 400) {
            if (action === "delete") {
                throw new HTTPError({
                    status: 400,
                    message: "Cannot delete a published changelog entry. Archive it first.",
                    data: {
                        error: "cannot_delete_published",
                        message: "Cannot delete a published changelog entry. Archive it first.",
                    },
                });
            }
            throw new HTTPError({
                status: 400,
                message: "Invalid changelog entry fields.",
                data: {
                    error: "invalid_request",
                    message: "Invalid changelog entry fields.",
                },
            });
        }
    }
    throw err;
}
