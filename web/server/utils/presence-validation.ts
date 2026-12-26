import { HTTPError } from "vite-hub/server";
import type { H3Event } from "vite-hub/server";

import type { BotActivityType, BotPresenceUpdatePayload } from "../../shared/types/voicett";
import { countCodePoints } from "../../shared/utils/changelog-text";
import { MAX_BOT_PRESENCE_TEXT_LEN, sanitizePresenceText } from "../../shared/utils/presence-text";
import { detectSensitiveSecretPatterns } from "../../shared/utils/prompt-injection";
import type { EnvRecord } from "./env";
import { scheduleSecurityIncident } from "./security-store";
import {
    normalizeBotActivityType,
    normalizeBotOnlineStatus,
    VoicettApiError,
} from "./voicett-client";

function badRequest(code: string, message: string): never {
    throw new HTTPError({
        status: 400,
        message,
        data: { error: code, message },
    });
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

export function checkPresenceDlp(params: {
    event?: H3Event;
    env: EnvRecord;
    source: "admin_api" | "mcp";
    actorId?: string;
    activityText: string;
}): string[] {
    const hits = detectSensitiveSecretPatterns(params.activityText);
    if (hits.length === 0) {
        return hits;
    }
    scheduleSecurityIncident(
        params.event,
        params.env,
        {
            fingerprint: `dlp:${params.source}:presence`,
            category: "prompt_injection",
            severity: "high",
            title: `Blocked ${params.source === "mcp" ? "MCP " : ""}bot presence update containing sensitive pattern`,
            description: `Outbound bot presence update was blocked by DLP rules (${hits.join(", ")}).`,
            evidence: {
                matched_rules: hits.join(", "),
                source: params.source,
                ...(params.actorId ? { actor: params.actorId } : {}),
            },
        },
        {
            source: params.source,
            eventType: "dlp_presence_blocked",
            actorId: params.actorId,
            path: params.source === "mcp" ? "mcp:set_bot_presence" : "/api/admin/presence",
            summary: `Blocked bot presence write: ${hits.join(", ")}`,
            metadata: { rules: hits },
            alwaysRecordEvent: true,
        },
    );
    return hits;
}

export function mapPresenceUpstreamError(err: unknown): never {
    if (err instanceof VoicettApiError) {
        if (err.status === 400) {
            throw new HTTPError({
                status: 400,
                message: "Invalid bot presence settings.",
                data: {
                    error: "invalid_request",
                    message: "Invalid bot presence settings.",
                },
            });
        }
        if (err.status === 429) {
            throw new HTTPError({
                status: 429,
                message:
                    "Too many presence updates in a short time. Please wait a few seconds before trying again.",
                data: {
                    error: "rate_limited",
                    message:
                        "Too many presence updates in a short time. Please wait a few seconds before trying again.",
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
