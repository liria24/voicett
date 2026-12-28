import { HTTPError } from "vite-hub/server";

import { defineAdminApiHandler, readJsonObjectBody } from "../../utils/admin-api";
import { updateVoicettOfficialServer, VoicettApiError } from "../../utils/voicett-client";

const SNOWFLAKE_RE = /^\d{15,22}$/;

function validateOptionalSnowflake(raw: unknown, field: string): string {
    if (raw === undefined || raw === null || raw === "") {
        return "";
    }
    if (typeof raw !== "string" || !SNOWFLAKE_RE.test(raw.trim())) {
        throw new HTTPError({
            status: 400,
            message: `${field} must be a valid Discord ID.`,
            data: { error: "invalid_field", message: `${field} must be a valid Discord ID.` },
        });
    }
    return raw.trim();
}

export default defineAdminApiHandler(
    async ({ event, env, owner }) => {
        const body = await readJsonObjectBody(event);
        const guildId = validateOptionalSnowflake(body.guild_id, "guild_id");
        if (!guildId) {
            throw new HTTPError({
                status: 400,
                message: "guild_id is required.",
                data: { error: "invalid_guild_id", message: "guild_id is required." },
            });
        }
        const reviewChannelId = validateOptionalSnowflake(
            body.review_channel_id,
            "review_channel_id",
        );
        const announceChannelId = validateOptionalSnowflake(
            body.announce_channel_id,
            "announce_channel_id",
        );
        const autoCrosspost = typeof body.auto_crosspost === "boolean" ? body.auto_crosspost : true;

        try {
            return await updateVoicettOfficialServer(env, owner.discordId, {
                guild_id: guildId,
                review_channel_id: reviewChannelId,
                announce_channel_id: announceChannelId,
                auto_crosspost: autoCrosspost,
            });
        } catch (err) {
            if (err instanceof VoicettApiError && err.status === 400) {
                throw new HTTPError({
                    status: 400,
                    message: err.message || "Invalid official server configuration.",
                    data: {
                        error: "invalid_official_server",
                        message: err.message || "Invalid official server configuration.",
                    },
                });
            }
            throw err;
        }
    },
    {
        error: "official_server_update_failed",
        message: "Unable to save official Discord server settings.",
    },
);
