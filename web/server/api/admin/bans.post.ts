import type {
    AdminBanCreatePayload,
    ModerationBanScope,
    ModerationBanStreamPlatform,
    ModerationBanTargetType,
} from "../../../shared/types/voicett";
import { countCodePoints } from "../../../shared/utils/text";
import {
    createAdminHttpError,
    defineAdminApiHandler,
    readJsonObjectBody,
} from "../../utils/admin-api";
import { recordSecurityEvent } from "../../utils/security-store";
import { VoicettApiError, createVoicettBan } from "../../utils/voicett-client";

const VALID_TARGET_TYPES: ReadonlySet<string> = new Set([
    "discord_guild",
    "discord_user",
    "stream_account",
    "stream_source",
    "stream_viewer",
]);
const TARGET_KEY_PREFIX: Record<ModerationBanTargetType, string> = {
    discord_guild: "dg_",
    discord_user: "du_",
    stream_account: "sa_",
    stream_source: "sc_",
    stream_viewer: "sv_",
};
const SUBJECT_KEY_RE = /^(dg|du|sa|sc|sv)_[0-9a-f]{16}$/;
const VALID_SCOPES: ReadonlySet<string> = new Set(["all", "feedback", "tts"]);
const VALID_PLATFORMS: ReadonlySet<string> = new Set(["twitch", "youtube"]);
const MAX_BAN_DURATION_SECONDS = 10 * 365 * 24 * 3600;
const MAX_BAN_REASON_RUNES = 300;
const MAX_RAW_ID_LENGTH = 128;

function optionalString(raw: unknown): string | undefined {
    if (typeof raw !== "string") {
        return undefined;
    }
    const trimmed = raw.trim();
    return trimmed.length > 0 ? trimmed : undefined;
}

export default defineAdminApiHandler(
    async ({ event, env, owner, waitUntil }) => {
        const body = await readJsonObjectBody(event);

        const rawTarget = optionalString(body.target_type)?.toLowerCase();
        if (!rawTarget || !VALID_TARGET_TYPES.has(rawTarget)) {
            throw createAdminHttpError(
                400,
                "invalid_target_type",
                "target_type must be discord_guild, discord_user, stream_account, stream_source, or stream_viewer.",
            );
        }
        const targetType = rawTarget as ModerationBanTargetType;

        const subjectKey = optionalString(body.subject_key);
        const rawId = optionalString(body.raw_id);
        if ((!subjectKey && !rawId) || (subjectKey && rawId)) {
            throw createAdminHttpError(
                400,
                "invalid_subject",
                "Provide either subject_key or raw_id (not both).",
            );
        }
        if (subjectKey) {
            if (
                !SUBJECT_KEY_RE.test(subjectKey) ||
                !subjectKey.startsWith(TARGET_KEY_PREFIX[targetType])
            ) {
                throw createAdminHttpError(
                    400,
                    "invalid_subject_key",
                    `subject_key must be a valid ${TARGET_KEY_PREFIX[targetType]}<16-hex> pseudonymous key.`,
                );
            }
        }
        if (rawId) {
            if (rawId.length > MAX_RAW_ID_LENGTH || /\s/.test(rawId)) {
                throw createAdminHttpError(
                    400,
                    "invalid_raw_id",
                    "raw_id must be a non-empty identifier of at most 128 characters without whitespace.",
                );
            }
        }

        const rawScope = optionalString(body.scope)?.toLowerCase() ?? "all";
        if (!VALID_SCOPES.has(rawScope)) {
            throw createAdminHttpError(
                400,
                "invalid_scope",
                "scope must be all, feedback, or tts.",
            );
        }
        const scope = rawScope as ModerationBanScope;

        const rawPlatform = optionalString(body.platform)?.toLowerCase();
        let platform: ModerationBanStreamPlatform | undefined;
        if (rawPlatform !== undefined) {
            if (!VALID_PLATFORMS.has(rawPlatform)) {
                throw createAdminHttpError(
                    400,
                    "invalid_platform",
                    "platform must be twitch or youtube.",
                );
            }
            platform = rawPlatform as ModerationBanStreamPlatform;
        }
        if (
            rawId &&
            (targetType === "stream_source" || targetType === "stream_viewer") &&
            !platform
        ) {
            throw createAdminHttpError(
                400,
                "invalid_platform",
                "platform (twitch or youtube) is required when banning a livestream source or viewer by raw_id.",
            );
        }

        const reason = optionalString(body.reason);
        if (reason && countCodePoints(reason) > MAX_BAN_REASON_RUNES) {
            throw createAdminHttpError(
                400,
                "invalid_reason",
                `reason must be at most ${MAX_BAN_REASON_RUNES} characters.`,
            );
        }

        let durationSeconds: number | undefined;
        if (body.duration_seconds !== undefined && body.duration_seconds !== null) {
            if (
                typeof body.duration_seconds !== "number" ||
                !Number.isFinite(body.duration_seconds) ||
                !Number.isInteger(body.duration_seconds) ||
                body.duration_seconds <= 0 ||
                body.duration_seconds > MAX_BAN_DURATION_SECONDS
            ) {
                throw createAdminHttpError(
                    400,
                    "invalid_duration",
                    "duration_seconds must be a positive integer within 10 years.",
                );
            }
            durationSeconds = body.duration_seconds;
        }

        const expiresAt = optionalString(body.expires_at);
        if (expiresAt !== undefined) {
            if (durationSeconds !== undefined) {
                throw createAdminHttpError(
                    400,
                    "invalid_duration",
                    "Provide either duration_seconds or expires_at (not both).",
                );
            }
            const parsedMs = Date.parse(expiresAt);
            const nowMs = Date.now();
            if (
                !Number.isFinite(parsedMs) ||
                parsedMs <= nowMs ||
                parsedMs > nowMs + MAX_BAN_DURATION_SECONDS * 1000
            ) {
                throw createAdminHttpError(
                    400,
                    "invalid_expires_at",
                    "expires_at must be a valid future RFC3339 timestamp within 10 years.",
                );
            }
        }

        const payload: AdminBanCreatePayload = {
            target_type: targetType,
            ...(subjectKey ? { subject_key: subjectKey } : {}),
            ...(rawId ? { raw_id: rawId } : {}),
            ...(platform ? { platform } : {}),
            scope,
            ...(reason ? { reason } : {}),
            created_by: owner.name || owner.discordId || owner.id,
            ...(durationSeconds !== undefined ? { duration_seconds: durationSeconds } : {}),
            ...(expiresAt ? { expires_at: expiresAt } : {}),
        };

        try {
            const created = await createVoicettBan(env, payload);
            waitUntil(
                recordSecurityEvent(env, {
                    source: "admin_api",
                    eventType: "moderation_ban_created",
                    severity: "info",
                    actorId: owner.discordId ?? owner.id,
                    path: "/api/admin/bans",
                    summary: `Banned ${created.item.target_type} ${created.item.subject_key} (${created.item.scope})`,
                    metadata: {
                        ban_id: created.item.id,
                        target_type: created.item.target_type,
                        subject_key: created.item.subject_key,
                        scope: created.item.scope,
                        disconnected_sessions: created.disconnected_sessions,
                    },
                }),
            );
            return created;
        } catch (err) {
            if (err instanceof VoicettApiError && (err.status === 400 || err.status === 404)) {
                throw createAdminHttpError(err.status, err.code, err.message);
            }
            throw err;
        }
    },
    {
        error: "ban_create_failed",
        message: "Unable to create moderation ban.",
    },
);
