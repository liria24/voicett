import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import type { BotActivityType, BotOnlineStatus } from "../../../shared/types/voicett";
import { countCodePoints } from "../../../shared/utils/changelog-text";
import {
    MAX_BOT_PRESENCE_TEXT_LEN,
    sanitizePresenceText,
} from "../../../shared/utils/presence-text";
import { checkPresenceDlp } from "../../utils/presence-validation";
import { getRuntimeEnv } from "../../utils/runtime-env";
import {
    fetchVoicettPresence,
    resetVoicettPresence,
    updateVoicettPresence,
    VoicettApiError,
} from "../../utils/voicett-client";

export default defineMcpTool({
    title: "Set Bot Presence",
    description:
        "Update or reset the Discord bot's live presence (online status, activity type, and status message). Persisted in SQLite across restarts and applied live to Discord. Set reset=true to restore the default status ('Let me in with /join'), or omit individual fields to keep their current values.",
    input: z.object({
        reset: z
            .boolean()
            .default(false)
            .describe("Reset presence back to factory defaults (online, custom, default message)."),
        status: z
            .enum(["online", "idle", "dnd", "invisible"])
            .optional()
            .describe("Discord online indicator. Omit to keep the current status."),
        activity_type: z
            .enum(["none", "custom", "playing", "listening", "watching", "competing"])
            .optional()
            .describe(
                "Discord activity type. Use 'none' (or empty activity_text) to clear the status message.",
            ),
        activity_text: z
            .string()
            .max(256)
            .optional()
            .describe(
                "Single-line status message (max 128 characters). Pass empty string '' to clear the activity.",
            ),
    }),
    annotations: {
        readOnlyHint: false,
        destructiveHint: false,
        idempotentHint: true,
        openWorldHint: false,
    },
    async handler({ reset, status, activity_type, activity_text }, { event, caller }) {
        const env = getRuntimeEnv(event);

        try {
            if (reset) {
                if (
                    status !== undefined ||
                    activity_type !== undefined ||
                    activity_text !== undefined
                ) {
                    throw new McpToolError(
                        "Cannot combine reset=true with status, activity_type, or activity_text.",
                    );
                }
                return await resetVoicettPresence(env);
            }

            if (
                status === undefined &&
                activity_type === undefined &&
                activity_text === undefined
            ) {
                throw new McpToolError(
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
                throw new McpToolError(
                    `Status message must be at most ${MAX_BOT_PRESENCE_TEXT_LEN} characters.`,
                );
            }

            if (nextType === "none") {
                nextText = "";
            } else if (nextText === "") {
                if (activity_type !== undefined && activity_text !== "") {
                    throw new McpToolError(
                        `Provide a non-empty activity_text when setting activity_type to '${activity_type}', or use activity_type='none' to clear the activity.`,
                    );
                }
                nextType = "none";
            }

            const dlpHits = checkPresenceDlp({
                event,
                env,
                source: "mcp",
                actorId: caller?.discordId,
                activityText: nextText,
            });
            if (dlpHits.length > 0) {
                throw new McpToolError(
                    "Blocked bot presence update: message matched a sensitive secret or exfiltration pattern.",
                );
            }

            return await updateVoicettPresence(env, {
                status: nextStatus,
                activity_type: nextType,
                activity_text: nextText,
            });
        } catch (cause) {
            if (cause instanceof McpToolError) {
                throw cause;
            }
            if (cause instanceof VoicettApiError) {
                if (cause.status === 429) {
                    throw new McpToolError(
                        "Presence updates are temporarily rate-limited. Wait a few seconds and retry.",
                        { cause },
                    );
                }
                if (cause.status === 400) {
                    throw new McpToolError("Invalid bot presence parameters.", { cause });
                }
                if (cause.status === 503) {
                    throw new McpToolError(
                        "The voicett bot API is temporarily unavailable or restarting.",
                        { cause },
                    );
                }
                throw new McpToolError("Unable to update bot presence right now.", { cause });
            }
            throw cause;
        }
    },
});
