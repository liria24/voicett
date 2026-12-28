import type { H3Event } from "vite-hub/server";

import type {
    BotActivityType,
    BotOnlineStatus,
    BotPresenceUpdatePayload,
} from "../../shared/types/voicett";
import { MAX_BOT_PRESENCE_TEXT_LEN, sanitizePresenceText } from "../../shared/utils/presence-text";
import { countCodePoints } from "../../shared/utils/text";
import { createAdminHttpError } from "./admin-api";
import type { EnvRecord } from "./env";
import { runOutboundDlpGuard } from "./security/dlp";
import {
    fetchVoicettPresence,
    normalizeBotActivityType,
    normalizeBotOnlineStatus,
    VoicettApiError,
} from "./voicett-client";

function badRequest(code: string, message: string): never {
    throw createAdminHttpError(400, code, message);
}

export class PresencePolicyError extends Error {
    constructor(message: string) {
        super(message);
        this.name = "PresencePolicyError";
    }
}

export function parsePresenceUpdateBody(body: Record<string, unknown>): BotPresenceUpdatePayload {
    const status = typeof body.status === "string" ? normalizeBotOnlineStatus(body.status) : null;
    if (!status) {
        badRequest("invalid_status", "Status must be online, idle, dnd, or invisible.");
    }

    let rawText = "";
    if ("activity_text" in body && body.activity_text !== undefined) {
        if (typeof body.activity_text !== "string") {
            badRequest("invalid_activity_text", "activity_text must be a string.");
        }
        rawText = body.activity_text;
    }
    let activityText = sanitizePresenceText(rawText);
    if (countCodePoints(activityText) > MAX_BOT_PRESENCE_TEXT_LEN) {
        badRequest(
            "activity_text_too_long",
            `Status message must be at most ${MAX_BOT_PRESENCE_TEXT_LEN} characters.`,
        );
    }

    let activityType: BotActivityType;
    if (
        !("activity_type" in body) ||
        body.activity_type === undefined ||
        (typeof body.activity_type === "string" && body.activity_type.trim() === "")
    ) {
        activityType = activityText ? "custom" : "none";
    } else {
        const parsed =
            typeof body.activity_type === "string"
                ? normalizeBotActivityType(body.activity_type)
                : null;
        if (!parsed) {
            badRequest(
                "invalid_activity_type",
                "Activity type must be none, custom, playing, listening, watching, or competing.",
            );
        }
        activityType = parsed;
    }

    if (activityType === "none") {
        activityText = "";
    } else if (activityText === "") {
        activityType = "none";
    }

    return {
        status,
        activity_type: activityType,
        activity_text: activityText,
    };
}

/**
 * Merges a partial bot presence update (used by MCP `set_bot_presence`) with current live presence
 * only when omitted fields require reading current state, enforcing length and activity consistency.
 */
export async function resolvePartialPresencePayload(
    env: EnvRecord,
    patch: {
        status?: BotOnlineStatus;
        activity_type?: BotActivityType;
        activity_text?: string;
    },
): Promise<BotPresenceUpdatePayload> {
    const { status, activity_type, activity_text } = patch;
    if (status === undefined && activity_type === undefined && activity_text === undefined) {
        throw new PresencePolicyError(
            "Provide at least one of status, activity_type, or activity_text (or set reset=true).",
        );
    }

    let nextStatus: BotOnlineStatus;
    let nextType: BotActivityType;
    let nextText: string;

    const needsCurrent =
        status === undefined ||
        (activity_type === undefined && activity_text !== "") ||
        (activity_text === undefined && activity_type !== "none");

    if (needsCurrent) {
        const current = await fetchVoicettPresence(env, { refresh: true });
        nextStatus = status ?? current.presence.status;
        const rawText =
            activity_text !== undefined ? activity_text : current.presence.activity_text;
        nextText = sanitizePresenceText(rawText);

        if (activity_type !== undefined) {
            nextType = activity_type;
        } else if (nextText === "") {
            nextType = "none";
        } else {
            nextType =
                current.presence.activity_type === "none"
                    ? "custom"
                    : current.presence.activity_type;
        }
    } else {
        nextStatus = status;
        nextText = sanitizePresenceText(activity_text ?? "");
        nextType = activity_type ?? (nextText === "" ? "none" : "custom");
    }

    if (countCodePoints(nextText) > MAX_BOT_PRESENCE_TEXT_LEN) {
        throw new PresencePolicyError(
            `Status message must be at most ${MAX_BOT_PRESENCE_TEXT_LEN} characters.`,
        );
    }

    if (nextType === "none") {
        nextText = "";
    } else if (nextText === "") {
        if (activity_type !== undefined && activity_text !== "") {
            throw new PresencePolicyError(
                `Provide a non-empty activity_text when setting activity_type to '${activity_type}', or use activity_type='none' to clear the activity.`,
            );
        }
        nextType = "none";
    }

    return {
        status: nextStatus,
        activity_type: nextType,
        activity_text: nextText,
    };
}

export function checkPresenceDlp(params: {
    event?: H3Event;
    env: EnvRecord;
    source: "admin_api" | "mcp";
    actorId?: string;
    activityText: string;
}): string[] {
    return runOutboundDlpGuard({
        event: params.event,
        env: params.env,
        fields: [params.activityText],
        fingerprint: `dlp:${params.source}:presence`,
        title: `Blocked ${params.source === "mcp" ? "MCP " : ""}bot presence update containing sensitive pattern`,
        descriptionPrefix: "Outbound bot presence update was blocked by DLP rules",
        evidence: { source: params.source },
        source: params.source,
        eventType: "dlp_presence_blocked",
        actorId: params.actorId,
        path: params.source === "mcp" ? "mcp:set_bot_presence" : "/api/admin/presence",
        summaryPrefix: "Blocked bot presence write",
    });
}

export function mapPresenceUpstreamError(err: unknown): never {
    if (err instanceof VoicettApiError) {
        if (err.status === 400) {
            throw createAdminHttpError(400, "invalid_request", "Invalid bot presence settings.");
        }
        if (err.status === 429) {
            throw createAdminHttpError(
                429,
                "rate_limited",
                "Too many presence updates in a short time. Please wait a few seconds before trying again.",
            );
        }
        if (err.status === 503) {
            throw createAdminHttpError(
                503,
                "service_unavailable",
                "Bot is temporarily unavailable or restarting for deployment. Try again shortly.",
            );
        }
    }
    throw err;
}
