import { APIError } from "better-auth/api";
import { defineAuth } from "vite-hub/auth";
import { authDatabase } from "vite-hub/auth/database";
import { mcpOAuth } from "vite-hub/auth/mcp";
import { readDiscordClientId, readDiscordClientSecret } from "./utils/env";
import { resolveTrustedOrigins } from "./utils/origin";
import { isBotOwner } from "./utils/owner";
import { getRuntimeEnv } from "./utils/runtime-env";

function extractDiscordId(user: Record<string, unknown>): string {
    const direct = user.discordId;
    if (typeof direct === "string" && direct.trim().length > 0) {
        return direct.trim();
    }
    const email = typeof user.email === "string" ? user.email : "";
    const match = /^(\d{17,22})@users\.discord\.invalid$/i.exec(email);
    return match?.[1] ?? "";
}

export default defineAuth(({ request, requestOrigin }) => {
    const runtimeEnv = getRuntimeEnv(request);
    const clientId = readDiscordClientId(runtimeEnv) ?? "";
    const clientSecret = readDiscordClientSecret(runtimeEnv) ?? "";

    return {
        appName: "voicett",
        baseURL: requestOrigin,
        database: authDatabase(),
        trustedOrigins: resolveTrustedOrigins(requestOrigin, runtimeEnv),
        session: {
            cookieCache: {
                enabled: true,
                maxAge: 5 * 60,
            },
        },
        emailAndPassword: {
            enabled: false,
        },
        user: {
            additionalFields: {
                discordId: {
                    type: "string",
                    required: false,
                    input: false,
                },
            },
        },
        socialProviders: {
            discord: {
                clientId,
                clientSecret,
                disableDefaultScope: true,
                scope: ["identify"],
                mapProfileToUser: async (profile) => {
                    const env = getRuntimeEnv();
                    const allowed = await isBotOwner(env, profile.id);
                    if (!allowed) {
                        throw new APIError("FORBIDDEN", {
                            code: "BOT_OWNER_REQUIRED",
                            message: "Only voicett bot owners can access this console.",
                        });
                    }
                    const displayName =
                        profile.global_name?.trim() ||
                        profile.username?.trim() ||
                        `Owner ${profile.id}`;
                    return {
                        name: displayName,
                        email: `${profile.id}@users.discord.invalid`,
                        emailVerified: true,
                        image: profile.image_url || undefined,
                        discordId: profile.id,
                    };
                },
            },
        },
        plugins: [
            ...mcpOAuth({
                resource: `${requestOrigin}/mcp`,
                loginPage: "/login",
                consentPage: "/oauth/consent",
            }),
        ],
        access: {
            signIn: "/login",
            afterSignIn: "/admin",
            pages: {
                "/admin/**": "user",
                "/uptime": false,
            },
            policy: {
                recheck: "5m",
                allow: async ({ user }) => {
                    const discordId = extractDiscordId(user);
                    if (!discordId) {
                        return false;
                    }
                    return isBotOwner(getRuntimeEnv(), discordId);
                },
            },
        },
    };
});
