import { APIError } from "better-auth/api";
import { defineAuth } from "vite-hub/auth";
import { authDatabase } from "vite-hub/auth/database";
import { mcpOAuth } from "vite-hub/auth/mcp";
import { getRuntimeContext } from "vite-hub/runtime";
import { readDiscordClientId, readDiscordClientSecret } from "./utils/env";
import { resolveTrustedOrigins } from "./utils/origin";
import { extractUserDiscordId, isBotOwner } from "./utils/owner";
import { getRuntimeEnv } from "./utils/runtime-env";
import {
    extractRequestNetworkInfo,
    type RequestLike,
    securityBurstTracker,
} from "./utils/security-request";
import {
    observeKnownOrigin,
    readAllowedCountries,
    readSecurityMonitorState,
    recordSecurityEvent,
    reportSecurityIncident,
    upsertSecurityIncident,
} from "./utils/security-store";
import { readD1Database } from "./utils/uptime-monitor";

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

const AUTH_DENIED_WINDOW_MS = 10 * 60_000;

function scheduleRequestBackground(request: RequestLike | undefined, work: Promise<unknown>): void {
    const safe = work.catch(() => undefined);
    if (request instanceof Request) {
        try {
            getRuntimeContext(request).waitUntil(safe);
            return;
        } catch {
            // Fall through when Standard Context is unavailable.
        }
    }
    void safe;
}

async function recordOwnerSignInAnomaly(
    discordId: string,
    request: RequestLike | undefined,
): Promise<void> {
    const env = getRuntimeEnv(request);
    const net = extractRequestNetworkInfo(request);
    const db = readD1Database(env);

    await recordSecurityEvent(env, {
        source: "auth",
        eventType: "owner_login_success",
        severity: "info",
        actorId: discordId,
        ipAddress: net.ipAddress,
        country: net.country,
        asn: net.asn,
        userAgent: net.userAgent,
        path: net.path,
        summary: `Bot owner ${discordId} signed in${net.country ? ` from ${net.country}` : ""}`,
    });

    const allowedCountries = readAllowedCountries(env);
    if (allowedCountries.length > 0 && net.country && !allowedCountries.includes(net.country)) {
        await reportSecurityIncident(
            env,
            {
                fingerprint: `auth:disallowed_country:${discordId}:${net.country}`,
                category: "account_takeover",
                severity: "high",
                title: `Owner login from disallowed country (${net.country})`,
                description: `Discord owner ${discordId} completed sign-in from ${net.country} (allowed: ${allowedCountries.join(", ")}).`,
                evidence: {
                    discord_id: discordId,
                    ip: net.ipAddress,
                    country: net.country,
                    asn: net.asn,
                    user_agent: net.userAgent,
                },
            },
            {
                source: "auth",
                eventType: "owner_disallowed_country",
                actorId: discordId,
                net,
                summary: `Owner login from disallowed country ${net.country}`,
            },
        );
        return;
    }

    if (!db) {
        return;
    }
    const state = await readSecurityMonitorState(db);
    const [countryObs, asnObs] = await Promise.all([
        net.country
            ? observeKnownOrigin(db, "owner_country", net.country, {
                  trusted: state.baseline_initialized === 0,
              })
            : Promise.resolve(null),
        net.asn
            ? observeKnownOrigin(db, "owner_asn", net.asn, {
                  trusted: state.baseline_initialized === 0,
              })
            : Promise.resolve(null),
    ]);

    if (state.baseline_initialized === 1 && (countryObs?.isNew || asnObs?.isNew)) {
        const isCountryNew = countryObs?.isNew === true;
        await upsertSecurityIncident(env, {
            fingerprint: isCountryNew
                ? `auth:new_country:${discordId}:${net.country}`
                : `auth:new_asn:${discordId}:${net.asn}`,
            category: "account_takeover",
            severity: isCountryNew ? "high" : "medium",
            title: isCountryNew
                ? `Owner login from previously unseen country (${net.country})`
                : `Owner login from previously unseen ASN (${net.asn})`,
            description: `Discord owner ${discordId} signed in from an unrecognized network origin.`,
            evidence: {
                discord_id: discordId,
                ip: net.ipAddress,
                country: net.country,
                asn: net.asn,
                user_agent: net.userAgent,
            },
        });
    }
}

async function mapDiscordProfileToUser(profile: DiscordProfileInput, request?: RequestLike) {
    const env = getRuntimeEnv(request);
    const allowed = await isBotOwner(env, profile.id, {
        waitUntil: (promise) => scheduleRequestBackground(request, promise),
    });
    if (!allowed) {
        const net = extractRequestNetworkInfo(request);
        const hits = securityBurstTracker.record(
            `owner_denied:${profile.id}:${net.ipAddress ?? "unknown"}`,
            AUTH_DENIED_WINDOW_MS,
        );
        const severity = hits >= 3 ? "high" : "medium";
        scheduleRequestBackground(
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

    scheduleRequestBackground(request, recordOwnerSignInAnomaly(profile.id, request));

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

async function allowBotOwnerAccess(
    { user }: { user: Record<string, unknown> },
    request?: RequestLike,
): Promise<boolean> {
    const discordId = extractUserDiscordId(user);
    if (!discordId) {
        return false;
    }
    const env = getRuntimeEnv(request);
    const allowed = await isBotOwner(env, discordId, {
        waitUntil: (promise) => scheduleRequestBackground(request, promise),
    });
    if (!allowed) {
        const net = extractRequestNetworkInfo(request);
        scheduleRequestBackground(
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
                mapProfileToUser: (profile: DiscordProfileInput) =>
                    mapDiscordProfileToUser(profile, request),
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
                allow: (ctx: { user: Record<string, unknown> }) =>
                    allowBotOwnerAccess(ctx, request),
            },
        },
    };
});
