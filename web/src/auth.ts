import { APIError } from "better-auth/api";
import { defineAuth } from "void/auth";
import { type EnvRecord, readDiscordClientId, readDiscordClientSecret } from "./server/env";
import { resolveTrustedOrigins } from "./server/origin";
import { isBotOwner } from "./server/owner";

export default defineAuth(({ defaults, env, origin }) => {
    const envRecord = env as EnvRecord;
    const clientId = readDiscordClientId(envRecord) ?? "";
    const clientSecret = readDiscordClientSecret(envRecord) ?? "";

    return {
        ...defaults,
        trustedOrigins: resolveTrustedOrigins(origin, envRecord),
        session: {
            ...defaults.session,
            cookieCache: {
                enabled: true,
                maxAge: 5 * 60,
            },
        },
        emailAndPassword: {
            enabled: false,
        },
        socialProviders: {
            discord: {
                clientId,
                clientSecret,
                disableDefaultScope: true,
                scope: ["identify"],
                mapProfileToUser: async (profile) => {
                    const allowed = await isBotOwner(envRecord, profile.id);
                    if (!allowed) {
                        throw new APIError("FORBIDDEN", {
                            code: "BOT_OWNER_REQUIRED",
                            message: "Only voicett bot owners can access this console.",
                        });
                    }
                    const displayName =
                        profile.global_name?.trim() || profile.username?.trim() || `Owner ${profile.id}`;
                    return {
                        name: displayName,
                        email: `${profile.id}@users.discord.invalid`,
                        emailVerified: true,
                        image: profile.image_url || undefined,
                    };
                },
            },
        },
    };
});
