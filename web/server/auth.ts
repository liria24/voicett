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

const DISCORD_SCOPES = ["identify"];
// Keep cookieCache enabled: `@vite-hub/auth` requires `mcpOAuth(...)` inline inside `defineAuth`
// (top-level calls hit a Rolldown circular-init TDZ on `baseScopes`, and memoized factories are
// rejected by the static schema scanner), so Better Auth's signed cookie cache saves a D1 query
// per `/get-session` call.
const SESSION_CONFIG = {
    cookieCache: {
        enabled: true,
        maxAge: 60 * 5,
    },
};
const EMAIL_AND_PASSWORD_CONFIG = {
    enabled: false,
};

interface DiscordProfileInput {
    id: string;
    global_name?: string | null;
    username?: string | null;
    image_url?: string | null;
}

async function mapDiscordProfileToUser(profile: DiscordProfileInput) {
    const env = getRuntimeEnv();
    const allowed = await isBotOwner(env, profile.id);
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
        discordId: profile.id,
    };
}

async function allowBotOwnerAccess({ user }: { user: Record<string, unknown> }): Promise<boolean> {
    const discordId = extractDiscordId(user);
    if (!discordId) {
        return false;
    }
    return isBotOwner(getRuntimeEnv(), discordId);
}

export default defineAuth(({ request, requestOrigin }) => {
    const runtimeEnv = getRuntimeEnv(request);
    const clientId = readDiscordClientId(runtimeEnv) ?? "";
    const clientSecret = readDiscordClientSecret(runtimeEnv) ?? "";
    const trustedOrigins = resolveTrustedOrigins(requestOrigin, runtimeEnv);

    return {
        appName: "voicett",
        baseURL: requestOrigin,
        database: authDatabase(),
        trustedOrigins,
        // Keep cookieCache enabled (see SESSION_CONFIG above).
        session: SESSION_CONFIG,
        emailAndPassword: EMAIL_AND_PASSWORD_CONFIG,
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
                scope: DISCORD_SCOPES,
                mapProfileToUser: mapDiscordProfileToUser,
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
                allow: allowBotOwnerAccess,
            },
        },
    };
});
