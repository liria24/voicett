import { APIError, createAuthMiddleware } from "better-auth/api";
import { defineAuth } from "vite-hub/auth";
import { authDatabase } from "vite-hub/auth/database";
import { mcpOAuth } from "vite-hub/auth/mcp";

import { resolveAppDatabase, resolveRawD1Binding } from "./utils/d1";
import { readDiscordClientId, readDiscordClientSecret, readEnvString } from "./utils/env";
import {
    getLiveLegalConsentState,
    recordInitialLiveLegalConsentIfMissing,
} from "./utils/live-consent";
import { resolveTrustedOrigins } from "./utils/origin";
import { extractUserDiscordId, isBotOwner } from "./utils/owner";
import {
    assertAccountLinkAllowed,
    classifyOwnerOnlyRoute,
    normalizeDiscordUsername,
    syncDiscordUserIdFromAccount,
    verifyAuthoritativeBotOwner,
} from "./utils/owner-boundary";
import { createWaitUntil, getRuntimeEnv, scheduleWaitUntil } from "./utils/runtime-env";
import {
    recordOwnerSignInSecurity,
    reportSecurityIncident,
    upsertSecurityIncident,
} from "./utils/security-store";
import {
    extractPathnameFast,
    extractRequestNetworkInfo,
    securityBurstTracker,
} from "./utils/security/request";
import type { RequestLike } from "./utils/security/request";
import { isStreamOAuthProvider, upsertSealedStreamOAuthAccount } from "./utils/stream-tokens";
import { buildTwitchOidcClaimsBodyOverride } from "./utils/twitch-oidc";

const DISCORD_SCOPES = ["identify"];
// M-2: Explicitly disable default scopes on Twitch & Google so real email addresses are never requested.
const TWITCH_SCOPES = ["openid", "user:read:chat", "moderator:read:chat_settings"];
const TWITCH_CLAIMS = ["preferred_username", "picture"];
const GOOGLE_SCOPES = ["openid", "profile", "https://www.googleapis.com/auth/youtube.readonly"];

const TWITCH_SUB_RE = /^\d{1,32}$/;
const GOOGLE_SUB_RE = /^[A-Za-z0-9._-]{1,128}$/;

// Keep cookieCache enabled: `@vite-hub/auth` requires `mcpOAuth(...)` inline inside `defineAuth`
// (top-level calls hit a Rolldown circular-init TDZ on `baseScopes`, and memoized factories are
// rejected by the static schema scanner), so Better Auth's signed cookie cache saves a D1 query
// per `/get-session` call. Owner-only boundaries independently verify live D1 state (C3).
const SESSION_CONFIG = {
    cookieCache: {
        enabled: true,
        maxAge: 60 * 5,
    },
};
const EMAIL_AND_PASSWORD_CONFIG = {
    enabled: false,
};
// C3 & H-4: Explicitly disable implicit email-based linking in Better Auth 1.7+ (`disableImplicitLinking: true`)
// alongside empty `trustedProviders: []` so cross-provider email matches can never merge accounts.
// `allowDifferentEmails: true` allows explicit `/link-social` between synthetic Twitch & Google emails
// (`@users.twitch.invalid` <-> `@users.google.invalid`) while `databaseHooks.account.create.before`
// enforces bidirectional isolation between Discord owner accounts and Live broadcaster providers.
const ACCOUNT_CONFIG = {
    accountLinking: {
        enabled: true,
        disableImplicitLinking: true,
        trustedProviders: [] as string[],
        allowDifferentEmails: true,
    },
};

interface DiscordProfileInput {
    id: string;
    global_name?: string | null;
    username?: string | null;
    image_url?: string | null;
}

interface TwitchProfileInput {
    sub: string;
    preferred_username?: string | null;
    picture?: string | null;
}

interface GoogleProfileInput {
    sub: string;
    name?: string | null;
    picture?: string | null;
}

const AUTH_DENIED_WINDOW_MS = 10 * 60_000;
const PENDING_DISCORD_USERNAME_TTL_MS = 5 * 60_000;
const MAX_PENDING_DISCORD_USERNAMES = 16;

// Bounded resolved-value handoff between `mapDiscordProfileToUser` and `account.{create,update}.after`
// within the same OAuth callback so `user.discord_username` can stay `input: false` (never client-forgeable).
const pendingDiscordUsernames = new Map<string, { username: string; expiresAt: number }>();

function rememberPendingDiscordUsername(discordId: string, rawUsername: unknown): void {
    const username = normalizeDiscordUsername(rawUsername);
    if (!username || !discordId) {
        return;
    }
    const now = Date.now();
    for (const [key, entry] of pendingDiscordUsernames) {
        if (entry.expiresAt <= now) {
            pendingDiscordUsernames.delete(key);
        }
    }
    if (pendingDiscordUsernames.size >= MAX_PENDING_DISCORD_USERNAMES) {
        const oldest = pendingDiscordUsernames.keys().next().value;
        if (oldest !== undefined) {
            pendingDiscordUsernames.delete(oldest);
        }
    }
    pendingDiscordUsernames.set(discordId, {
        username,
        expiresAt: now + PENDING_DISCORD_USERNAME_TTL_MS,
    });
}

function readPendingDiscordUsername(discordId: string): string | null {
    const entry = pendingDiscordUsernames.get(discordId);
    if (!entry) {
        return null;
    }
    if (entry.expiresAt <= Date.now()) {
        pendingDiscordUsernames.delete(discordId);
        return null;
    }
    return entry.username;
}

function isLiveSyntheticEmail(email: unknown): boolean {
    if (typeof email !== "string") {
        return false;
    }
    const lower = email.trim().toLowerCase();
    return lower.endsWith("@users.twitch.invalid") || lower.endsWith("@users.google.invalid");
}

async function recordOwnerSignInAnomaly(
    discordId: string,
    request: RequestLike | undefined,
): Promise<void> {
    const env = getRuntimeEnv(request);
    const net = extractRequestNetworkInfo(request);
    await recordOwnerSignInSecurity(env, { discordId, net });
}

async function mapDiscordProfileToUser(profile: DiscordProfileInput, request?: RequestLike) {
    const env = getRuntimeEnv(request);
    const allowed = await isBotOwner(env, profile.id, {
        waitUntil: createWaitUntil(request),
    });
    if (!allowed) {
        const net = extractRequestNetworkInfo(request);
        const hits = securityBurstTracker.record(
            `owner_denied:${profile.id}:${net.ipAddress ?? "unknown"}`,
            AUTH_DENIED_WINDOW_MS,
        );
        const severity = hits >= 3 ? "high" : "medium";
        scheduleWaitUntil(
            request,
            reportSecurityIncident(
                env,
                {
                    fingerprint: `auth:owner_denied:${profile.id}`,
                    category: "unauthorized_access",
                    severity,
                    title: `Non-owner Discord login blocked (${profile.username || profile.id})`,
                    description: `Discord user ${profile.id} attempted to sign in to the voicett admin console without owner permissions (${hits} attempts in 10m).`,
                    evidence: {
                        discord_id: profile.id,
                        username: profile.username ?? undefined,
                        ip: net.ipAddress,
                        country: net.country,
                        asn: net.asn,
                        attempts_10m: hits,
                    },
                },
                {
                    source: "auth",
                    eventType: "owner_access_denied",
                    actorId: profile.id,
                    net,
                    summary: `Blocked non-owner Discord sign-in (${profile.id})`,
                    metadata: { attempts_10m: hits },
                },
            ),
        );

        throw new APIError("FORBIDDEN", {
            code: "BOT_OWNER_REQUIRED",
            message: "Only voicett bot owners can access this console.",
        });
    }

    scheduleWaitUntil(request, recordOwnerSignInAnomaly(profile.id, request));
    rememberPendingDiscordUsername(profile.id, profile.username);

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

function mapTwitchProfileToUser(profile: TwitchProfileInput) {
    const sub = typeof profile.sub === "string" ? profile.sub.trim() : "";
    if (!TWITCH_SUB_RE.test(sub)) {
        throw new APIError("BAD_REQUEST", {
            code: "INVALID_PROVIDER_PROFILE",
            message: "Invalid Twitch subject identifier.",
        });
    }
    return {
        name: profile.preferred_username?.trim() || `Twitch ${sub}`,
        email: `${sub.toLowerCase()}@users.twitch.invalid`,
        emailVerified: true,
        image: profile.picture || undefined,
    };
}

function mapGoogleProfileToUser(profile: GoogleProfileInput) {
    const sub = typeof profile.sub === "string" ? profile.sub.trim() : "";
    if (!GOOGLE_SUB_RE.test(sub)) {
        throw new APIError("BAD_REQUEST", {
            code: "INVALID_PROVIDER_PROFILE",
            message: "Invalid Google subject identifier.",
        });
    }
    return {
        name: profile.name?.trim() || `YouTube ${sub}`,
        email: `${sub.toLowerCase()}@users.google.invalid`,
        emailVerified: true,
        image: profile.picture || undefined,
    };
}

/**
 * Seals Twitch/Google OAuth tokens into `stream_oauth_accounts` (supporting partial access-only
 * updates when `refreshToken` is omitted) and unconditionally redacts plaintext `access_token`,
 * `refresh_token`, and `id_token` from Better Auth's `account` row, failing closed on error (H-1/L-3).
 */
async function sealStreamAccountTokensFromHook(
    account: Record<string, unknown>,
    request?: RequestLike,
): Promise<void> {
    const providerId = account.providerId;
    if (!isStreamOAuthProvider(providerId)) {
        return;
    }

    const env = getRuntimeEnv(request);
    const rawD1 = resolveRawD1Binding(env);
    const rowId = typeof account.id === "string" ? account.id.trim() : "";

    const redactAccountTokens = async (): Promise<void> => {
        if (!rawD1 || !rowId) {
            return;
        }
        await rawD1
            .prepare(
                "UPDATE account SET access_token = NULL, refresh_token = NULL, id_token = NULL WHERE id = ?",
            )
            .bind(rowId)
            .run();
    };

    const userId = typeof account.userId === "string" ? account.userId.trim() : "";
    const providerAccountId = typeof account.accountId === "string" ? account.accountId.trim() : "";
    const accessToken = typeof account.accessToken === "string" ? account.accessToken.trim() : "";
    const refreshToken =
        typeof account.refreshToken === "string" ? account.refreshToken.trim() : "";

    try {
        if (userId && providerAccountId && accessToken) {
            const db = resolveAppDatabase(env);
            if (!db) {
                throw new APIError("INTERNAL_SERVER_ERROR", {
                    code: "STREAM_TOKEN_STORAGE_UNAVAILABLE",
                    message: "Unable to persist sealed stream OAuth tokens.",
                });
            }

            const rawExp = account.accessTokenExpiresAt;
            const nowSec = Math.floor(Date.now() / 1000);
            let expiresAt = nowSec + (providerId === "twitch" ? 14_400 : 3_600);
            if (rawExp instanceof Date && Number.isFinite(rawExp.getTime())) {
                expiresAt = Math.floor(rawExp.getTime() / 1000);
            } else if (typeof rawExp === "number" && Number.isFinite(rawExp) && rawExp > 0) {
                expiresAt = rawExp > 1e12 ? Math.floor(rawExp / 1000) : Math.floor(rawExp);
            }
            const scopes = typeof account.scope === "string" ? account.scope : "";

            await upsertSealedStreamOAuthAccount(env, db, {
                userId,
                provider: providerId,
                providerAccountId,
                accessToken,
                refreshToken: refreshToken || undefined,
                expiresAt,
                scopes,
            });
        }
    } finally {
        // Always redact plaintext OAuth/ID tokens from Better Auth's `account` table (fail closed).
        await redactAccountTokens();
    }
}

/**
 * Populates `user.discord_id` server-side on Discord OAuth sign-up and sign-in.
 * Better Auth drops `input: false` `additionalFields` returned from `mapProfileToUser`, while
 * `input: false` must stay set to block client `/api/auth/update-user` forgery.
 */
async function syncDiscordUserIdFromAccountHook(
    account: Record<string, unknown>,
    request?: RequestLike,
): Promise<void> {
    if (account.providerId !== "discord") {
        return;
    }
    const env = getRuntimeEnv(request);
    const discordId = typeof account.accountId === "string" ? account.accountId.trim() : "";
    const allowed = await isBotOwner(env, discordId, {
        forceRefresh: true,
        waitUntil: createWaitUntil(request),
    });
    if (!allowed) {
        throw new APIError("FORBIDDEN", {
            code: "BOT_OWNER_REQUIRED",
            message: "Only voicett bot owners can access this console.",
        });
    }
    const rawD1 = resolveRawD1Binding(env);
    if (!rawD1) {
        throw new APIError("SERVICE_UNAVAILABLE", {
            code: "AUTH_STORAGE_UNAVAILABLE",
            message: "Database binding unavailable.",
        });
    }
    await syncDiscordUserIdFromAccount(rawD1, account, {
        discordUsername: readPendingDiscordUsername(discordId),
    });
}

async function allowBotOwnerAccess(
    { user }: { user: Record<string, unknown> },
    request?: RequestLike,
): Promise<boolean> {
    const env = getRuntimeEnv(request);
    const pathname = request?.url ? extractPathnameFast(request.url) : "";
    const ownerOnlyRoute = pathname ? classifyOwnerOnlyRoute(pathname) : null;

    const discordId = extractUserDiscordId(user);
    if (discordId) {
        const allowed = await isBotOwner(env, discordId, {
            waitUntil: createWaitUntil(request),
        });
        if (!allowed) {
            const net = extractRequestNetworkInfo(request);
            scheduleWaitUntil(
                request,
                upsertSecurityIncident(env, {
                    fingerprint: `auth:policy_denied:${discordId}`,
                    category: "unauthorized_access",
                    severity: "high",
                    title: `Revoked or non-owner session rejected (${discordId})`,
                    description: `Existing session for Discord user ${discordId} failed owner policy recheck.`,
                    evidence: {
                        discord_id: discordId,
                        ip: net.ipAddress,
                        country: net.country,
                        path: net.path,
                    },
                }),
            );
        }
        return allowed;
    }

    // C3 & M-3: Non-Discord Live broadcaster accounts fail closed when request pathname is absent
    // or targets any owner-only surface (admin, MCP, OAuth2).
    if (!pathname || ownerOnlyRoute !== null) {
        return false;
    }
    return isLiveSyntheticEmail(user.email);
}

export default defineAuth(({ request, requestOrigin }) => {
    const runtimeEnv = getRuntimeEnv(request);
    const clientId = readDiscordClientId(runtimeEnv) ?? "";
    const clientSecret = readDiscordClientSecret(runtimeEnv) ?? "";
    const twitchClientId = readEnvString(runtimeEnv, "AUTH_TWITCH_CLIENT_ID");
    const twitchClientSecret = readEnvString(runtimeEnv, "AUTH_TWITCH_CLIENT_SECRET");
    const googleClientId = readEnvString(runtimeEnv, "AUTH_GOOGLE_CLIENT_ID");
    const googleClientSecret = readEnvString(runtimeEnv, "AUTH_GOOGLE_CLIENT_SECRET");
    const trustedOrigins = resolveTrustedOrigins(requestOrigin, runtimeEnv);

    return {
        appName: "voicett",
        baseURL: requestOrigin,
        database: authDatabase(),
        trustedOrigins,
        // Keep cookieCache enabled (see SESSION_CONFIG above).
        session: SESSION_CONFIG,
        account: ACCOUNT_CONFIG,
        emailAndPassword: EMAIL_AND_PASSWORD_CONFIG,
        user: {
            additionalFields: {
                discordId: {
                    type: "string",
                    required: false,
                    // Keep `input: false` to block client `/api/auth/update-user` forgery;
                    // Better Auth also drops `input: false` fields from `mapProfileToUser`, so
                    // `databaseHooks.account.{create,update}.after` writes `user.discord_id`.
                    input: false,
                },
                discordUsername: {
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
                mapProfileToUser: (profile: DiscordProfileInput) =>
                    mapDiscordProfileToUser(profile, request),
            },
            ...(twitchClientId && twitchClientSecret
                ? {
                      twitch: {
                          clientId: twitchClientId,
                          clientSecret: twitchClientSecret,
                          disableDefaultScope: true,
                          scope: TWITCH_SCOPES,
                          claims: TWITCH_CLAIMS,
                          mapProfileToUser: (profile: TwitchProfileInput) =>
                              mapTwitchProfileToUser(profile),
                      },
                  }
                : {}),
            ...(googleClientId && googleClientSecret
                ? {
                      google: {
                          clientId: googleClientId,
                          clientSecret: googleClientSecret,
                          disableDefaultScope: true,
                          accessType: "offline" as const,
                          prompt: "consent" as const,
                          scope: GOOGLE_SCOPES,
                          mapProfileToUser: (profile: GoogleProfileInput) =>
                              mapGoogleProfileToUser(profile),
                      },
                  }
                : {}),
        },
        hooks: {
            before: createAuthMiddleware(async (ctx) => {
                const rawBody: unknown = ctx.body;
                const patchedBody = buildTwitchOidcClaimsBodyOverride(ctx.path, rawBody);
                if (patchedBody) {
                    return {
                        context: {
                            body: patchedBody,
                        },
                    };
                }
            }),
        },
        databaseHooks: {
            user: {
                create: {
                    after: async (user) => {
                        if (!isLiveSyntheticEmail(user.email)) {
                            return;
                        }
                        const userId = typeof user.id === "string" ? user.id.trim() : "";
                        if (!userId) {
                            return;
                        }
                        const db = resolveAppDatabase(runtimeEnv);
                        if (!db) {
                            return;
                        }
                        try {
                            await recordInitialLiveLegalConsentIfMissing(db, userId);
                        } catch (err) {
                            console.warn(
                                "[auth] failed to record initial live legal consent",
                                err instanceof Error ? err.message : String(err),
                            );
                        }
                    },
                },
            },
            account: {
                create: {
                    before: async (account) => {
                        const rawD1 = resolveRawD1Binding(runtimeEnv);
                        const check = await assertAccountLinkAllowed(rawD1, account);
                        if (!check.ok) {
                            throw new APIError(check.status ?? "FORBIDDEN", {
                                code: check.code ?? "ACCOUNT_LINK_DISALLOWED",
                                message:
                                    check.message ?? "This provider cannot be linked to this user.",
                            });
                        }
                        const providerId =
                            typeof account.providerId === "string" ? account.providerId.trim() : "";
                        const userId =
                            typeof account.userId === "string" ? account.userId.trim() : "";
                        if (isStreamOAuthProvider(providerId) && userId && rawD1) {
                            const existingAccount = await rawD1
                                .prepare(
                                    "SELECT 1 AS has_account FROM account WHERE user_id = ? LIMIT 1",
                                )
                                .bind(userId)
                                .first<{ has_account: number | null }>();
                            if (existingAccount?.has_account) {
                                const db = resolveAppDatabase(runtimeEnv);
                                if (db) {
                                    const consent = await getLiveLegalConsentState(db, userId);
                                    if (consent.requires_reconsent) {
                                        throw new APIError("FORBIDDEN", {
                                            code: "LEGAL_RECONSENT_REQUIRED",
                                            message:
                                                "Please review and accept the updated Terms of Service and Privacy Policy before linking another account.",
                                        });
                                    }
                                }
                            }
                        }
                        return { data: account };
                    },
                    after: async (account) => {
                        await syncDiscordUserIdFromAccountHook(account, request);
                        await sealStreamAccountTokensFromHook(account, request);
                    },
                },
                update: {
                    after: async (account) => {
                        await syncDiscordUserIdFromAccountHook(account, request);
                        await sealStreamAccountTokensFromHook(account, request);
                    },
                },
            },
        },
        plugins: [
            ...mcpOAuth({
                resource: `${requestOrigin}/mcp`,
                loginPage: "/login",
                consentPage: "/oauth/consent",
                provider: {
                    extensions: [
                        {
                            claims: {
                                async accessToken({ user }) {
                                    if (!user) {
                                        throw new APIError("FORBIDDEN", {
                                            code: "BOT_OWNER_REQUIRED",
                                            message:
                                                "Only voicett bot owners may obtain MCP OAuth tokens.",
                                        });
                                    }
                                    const verified = await verifyAuthoritativeBotOwner(
                                        runtimeEnv,
                                        user,
                                        {
                                            forceRefresh: true,
                                            waitUntil: createWaitUntil(request),
                                        },
                                    );
                                    if (!verified.ok) {
                                        throw new APIError("FORBIDDEN", {
                                            code: "BOT_OWNER_REQUIRED",
                                            message:
                                                "Only voicett bot owners may obtain MCP OAuth tokens.",
                                        });
                                    }
                                    return {};
                                },
                            },
                        },
                    ],
                },
            }),
        ],
        access: {
            signIn: "/login",
            afterSignIn: "/admin",
            pages: {
                "/admin/**": "user",
                "/live/**": "user",
                "/live/login": false,
                "/overlay/**": false,
                "/uptime": false,
                "/changelog": false,
                "/terms": false,
                "/privacy": false,
            },
            policy: {
                recheck: "5m",
                allow: (ctx: { user: Record<string, unknown> }) =>
                    allowBotOwnerAccess(ctx, request),
            },
        },
    };
});
