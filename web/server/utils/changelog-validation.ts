import { HTTPError } from "vite-hub/server";
import type { H3Event } from "vite-hub/server";

import type {
    ChangelogCategory,
    ChangelogPatchPayload,
    ChangelogStatus,
    ChangelogUpsertPayload,
} from "../../shared/types/voicett";
import { countCodePoints } from "../../shared/utils/changelog-text";
import { detectSensitiveSecretPatterns } from "../../shared/utils/prompt-injection";
import type { EnvRecord } from "./env";
import { scheduleSecurityIncident } from "./security-store";
import {
    normalizeChangelogCategory,
    normalizeChangelogStatus,
    VoicettApiError,
} from "./voicett-client";

const SLUG_RE = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;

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

export function validateSlugOrThrow(raw: unknown): string {
    if (typeof raw !== "string") {
        badRequest("invalid_slug", "Slug must be a lowercase kebab-case string.");
    }
    const slug = raw.trim().toLowerCase();
    if (!slug || slug.length > 80 || !SLUG_RE.test(slug)) {
        badRequest(
            "invalid_slug",
            "Slug must be 1..80 lowercase alphanumeric characters separated by hyphens.",
        );
    }
    return slug;
}

export function parseChangelogCreateBody(body: Record<string, unknown>): ChangelogUpsertPayload {
    const slug = validateSlugOrThrow(body.slug);
    const titleJa = readOptionalString(body, "title_ja", 100);
    if (!titleJa) {
        badRequest("invalid_title_ja", "Japanese title (title_ja) is required.");
    }
    const summaryJa = readOptionalString(body, "summary_ja", 500);
    if (!summaryJa) {
        badRequest("invalid_summary_ja", "Japanese summary (summary_ja) is required.");
    }

    let category: ChangelogCategory = "feature";
    if ("category" in body && body.category !== undefined) {
        if (typeof body.category !== "string") {
            badRequest(
                "invalid_category",
                "Category must be feature, improvement, fix, or announcement.",
            );
        }
        if (body.category.trim() !== "") {
            const parsed = normalizeChangelogCategory(body.category);
            if (!parsed) {
                badRequest(
                    "invalid_category",
                    "Category must be feature, improvement, fix, or announcement.",
                );
            }
            category = parsed;
        }
    }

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

    return {
        slug,
        version: readOptionalString(body, "version", 32) ?? "",
        category,
        status,
        ...(notifyOnJoin !== undefined ? { notify_on_join: notifyOnJoin } : {}),
        title_ja: titleJa,
        summary_ja: summaryJa,
        body_ja: readOptionalString(body, "body_ja", 4000) ?? "",
        title_en: readOptionalString(body, "title_en", 100) ?? "",
        summary_en: readOptionalString(body, "summary_en", 500) ?? "",
        body_en: readOptionalString(body, "body_en", 4000) ?? "",
    };
}

export function parseChangelogPatchBody(body: Record<string, unknown>): ChangelogPatchPayload {
    const patch: ChangelogPatchPayload = {};

    if ("slug" in body && body.slug !== undefined) {
        patch.slug = validateSlugOrThrow(body.slug);
    }
    const version = readOptionalString(body, "version", 32);
    if (version !== undefined) {
        patch.version = version;
    }
    if ("category" in body && body.category !== undefined) {
        const parsed =
            typeof body.category === "string" ? normalizeChangelogCategory(body.category) : null;
        if (!parsed) {
            badRequest(
                "invalid_category",
                "Category must be feature, improvement, fix, or announcement.",
            );
        }
        patch.category = parsed;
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

    const titleJa = readOptionalString(body, "title_ja", 100);
    if (titleJa !== undefined) {
        if (!titleJa) {
            badRequest("invalid_title_ja", "Japanese title (title_ja) cannot be empty.");
        }
        patch.title_ja = titleJa;
    }
    const summaryJa = readOptionalString(body, "summary_ja", 500);
    if (summaryJa !== undefined) {
        if (!summaryJa) {
            badRequest("invalid_summary_ja", "Japanese summary (summary_ja) cannot be empty.");
        }
        patch.summary_ja = summaryJa;
    }
    const bodyJa = readOptionalString(body, "body_ja", 4000);
    if (bodyJa !== undefined) {
        patch.body_ja = bodyJa;
    }
    const titleEn = readOptionalString(body, "title_en", 100);
    if (titleEn !== undefined) {
        patch.title_en = titleEn;
    }
    const summaryEn = readOptionalString(body, "summary_en", 500);
    if (summaryEn !== undefined) {
        patch.summary_en = summaryEn;
    }
    const bodyEn = readOptionalString(body, "body_en", 4000);
    if (bodyEn !== undefined) {
        patch.body_en = bodyEn;
    }

    if (Object.keys(patch).length === 0) {
        badRequest("empty_patch", "At least one changelog field must be provided.");
    }
    return patch;
}

export function checkChangelogDlp(params: {
    event?: H3Event;
    env: EnvRecord;
    source: "admin_api" | "mcp";
    slugOrId: string;
    actorId?: string;
    fields: readonly (string | undefined)[];
}): string[] {
    const hits = detectSensitiveSecretPatterns(...params.fields);
    if (hits.length === 0) {
        return hits;
    }
    scheduleSecurityIncident(
        params.event,
        params.env,
        {
            fingerprint: `dlp:${params.source}:changelog:${params.slugOrId}`,
            category: "prompt_injection",
            severity: "high",
            title: `Blocked ${params.source === "mcp" ? "MCP " : ""}changelog write containing sensitive pattern (${params.slugOrId})`,
            description: `Outbound changelog write for ${params.slugOrId} was blocked by DLP rules (${hits.join(", ")}).`,
            evidence: {
                target: params.slugOrId,
                matched_rules: hits.join(", "),
                source: params.source,
                ...(params.actorId ? { actor: params.actorId } : {}),
            },
        },
        {
            source: params.source,
            eventType: "dlp_changelog_blocked",
            actorId: params.actorId,
            path: params.source === "mcp" ? "mcp:upsert_changelog" : "/api/admin/changelog",
            summary: `Blocked changelog write (${params.slugOrId}): ${hits.join(", ")}`,
            metadata: { target: params.slugOrId, rules: hits },
            alwaysRecordEvent: true,
        },
    );
    return hits;
}

export function mapChangelogUpstreamError(
    err: unknown,
    action: "create" | "update" | "delete",
): never {
    if (err instanceof VoicettApiError) {
        if (err.status === 409) {
            throw new HTTPError({
                status: 409,
                message: "A changelog entry with this slug already exists.",
                data: {
                    error: "slug_conflict",
                    message: "A changelog entry with this slug already exists.",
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
