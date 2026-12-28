import { defineMcpTool, McpToolError } from "vite-hub/mcp";
import { z } from "zod";

import { withMcpVoicettError } from "../../utils/mcp-errors";
import {
    checkPresenceDlp,
    PresencePolicyError,
    resolvePartialPresencePayload,
} from "../../utils/presence-validation";
import { getRuntimeEnv } from "../../utils/runtime-env";
import { resetVoicettPresence, updateVoicettPresence } from "../../utils/voicett-client";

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

        return withMcpVoicettError(
            async () => {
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

                let payload;
                try {
                    payload = await resolvePartialPresencePayload(env, {
                        status,
                        activity_type,
                        activity_text,
                    });
                } catch (err) {
                    if (err instanceof PresencePolicyError) {
                        throw new McpToolError(err.message);
                    }
                    throw err;
                }

                const dlpHits = checkPresenceDlp({
                    event,
                    env,
                    source: "mcp",
                    actorId: caller?.discordId,
                    activityText: payload.activity_text,
                });
                if (dlpHits.length > 0) {
                    throw new McpToolError(
                        "Blocked bot presence update: message matched a sensitive secret or exfiltration pattern.",
                    );
                }

                return await updateVoicettPresence(env, payload);
            },
            "Unable to update bot presence right now.",
            {
                429: "Presence updates are temporarily rate-limited. Wait a few seconds and retry.",
                400: "Invalid bot presence parameters.",
                503: "The voicett bot API is temporarily unavailable or restarting.",
            },
        );
    },
});
