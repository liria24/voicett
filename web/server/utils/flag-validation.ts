import { HTTPError } from "vite-hub/server";

import type { FeatureFlagRolloutScope, FeatureFlagUpdatePayload } from "../../shared/types/voicett";
import { isRecord } from "./env";
import { VoicettApiError } from "./voicett-client";

export const SNOWFLAKE_ID_RE = /^\d{17,20}$/;
export const FEATURE_FLAG_KEY_RE = /^[a-z0-9]+(?:[._-][a-z0-9]+)*$/;
export const MAX_FEATURE_FLAG_KEY_LEN = 64;
export const MAX_FEATURE_FLAG_OVERRIDES = 100;

function badRequest(code: string, message: string): never {
    throw new HTTPError({
        status: 400,
        message,
        data: { error: code, message },
    });
}

export function normalizeFeatureFlagKey(raw: string | undefined): string | null {
    const trimmed = (raw ?? "").trim().toLowerCase();
    if (
        !trimmed ||
        trimmed.length > MAX_FEATURE_FLAG_KEY_LEN ||
        !FEATURE_FLAG_KEY_RE.test(trimmed)
    ) {
        return null;
    }
    return trimmed;
}

export function parseFeatureFlagKeyParam(raw: string | undefined): string {
    const normalized = normalizeFeatureFlagKey(raw);
    if (!normalized) {
        badRequest("invalid_flag_key", "Feature flag key is missing or invalid.");
    }
    return normalized;
}

export function normalizeRolloutScope(raw: unknown): FeatureFlagRolloutScope | null {
    if (typeof raw !== "string") {
        return null;
    }
    const normalized = raw.trim().toLowerCase();
    if (normalized === "guild" || normalized === "user") {
        return normalized;
    }
    return null;
}

function parseOverrideMap(
    raw: unknown,
    fieldName: "guild_overrides" | "user_overrides",
): Record<string, boolean> {
    if (raw === undefined || raw === null) {
        return {};
    }
    if (!isRecord(raw) || Array.isArray(raw)) {
        badRequest(
            `invalid_${fieldName}`,
            `${fieldName} must be an object mapping IDs to booleans.`,
        );
    }
    const entries = Object.entries(raw);
    if (entries.length > MAX_FEATURE_FLAG_OVERRIDES) {
        badRequest(
            `too_many_${fieldName}`,
            `${fieldName} cannot exceed ${MAX_FEATURE_FLAG_OVERRIDES} entries.`,
        );
    }
    const out: Record<string, boolean> = {};
    for (const [rawId, val] of entries) {
        const id = rawId.trim();
        if (!SNOWFLAKE_ID_RE.test(id)) {
            badRequest(
                `invalid_${fieldName}`,
                `Invalid Discord Snowflake ID in ${fieldName}: ${rawId}`,
            );
        }
        if (typeof val !== "boolean") {
            badRequest(
                `invalid_${fieldName}`,
                `Override value for ${id} in ${fieldName} must be a boolean.`,
            );
        }
        out[id] = val;
    }
    if (Object.keys(out).length > MAX_FEATURE_FLAG_OVERRIDES) {
        badRequest(
            `too_many_${fieldName}`,
            `${fieldName} cannot exceed ${MAX_FEATURE_FLAG_OVERRIDES} entries.`,
        );
    }
    return out;
}

export function parseFeatureFlagUpdateBody(
    body: Record<string, unknown>,
): FeatureFlagUpdatePayload {
    if (typeof body.enabled !== "boolean") {
        badRequest("invalid_enabled", "enabled must be a boolean.");
    }

    const rawPercent = body.rollout_percent;
    if (
        typeof rawPercent !== "number" ||
        !Number.isInteger(rawPercent) ||
        rawPercent < 0 ||
        rawPercent > 100
    ) {
        badRequest(
            "invalid_rollout_percent",
            "rollout_percent must be an integer between 0 and 100.",
        );
    }

    const scope = normalizeRolloutScope(body.rollout_scope);
    if (!scope) {
        badRequest("invalid_rollout_scope", 'rollout_scope must be "guild" or "user".');
    }

    const guildOverrides = parseOverrideMap(body.guild_overrides, "guild_overrides");
    const userOverrides = parseOverrideMap(body.user_overrides, "user_overrides");

    return {
        enabled: body.enabled,
        rollout_percent: rawPercent,
        rollout_scope: scope,
        guild_overrides: guildOverrides,
        user_overrides: userOverrides,
    };
}

export function mapFeatureFlagUpstreamError(err: unknown): never {
    if (err instanceof VoicettApiError) {
        if (err.status === 400) {
            throw new HTTPError({
                status: 400,
                message: "Invalid feature flag configuration.",
                data: {
                    error: "invalid_request",
                    message: "Invalid feature flag configuration.",
                },
            });
        }
        if (err.status === 404) {
            throw new HTTPError({
                status: 404,
                message: "Feature flag not found.",
                data: {
                    error: "not_found",
                    message: "Feature flag not found.",
                },
            });
        }
        if (err.status === 503) {
            throw new HTTPError({
                status: 503,
                message:
                    "Bot is temporarily unavailable or restarting for deployment. Try again shortly.",
                data: {
                    error: "service_unavailable",
                    message:
                        "Bot is temporarily unavailable or restarting for deployment. Try again shortly.",
                },
            });
        }
    }
    throw err;
}
