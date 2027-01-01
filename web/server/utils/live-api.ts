import { and, eq } from "drizzle-orm";
import { requireAuth } from "vite-hub/auth/server";
import { defineHandler, HTTPError } from "vite-hub/server";
import type { H3Event } from "vite-hub/server";

import type {
    LiveBinding,
    LiveConnectedAccount,
    LiveDictEntry,
    LiveMeResponse,
    LiveSession,
    LiveWorkspaceBundle,
    LiveWorkspaceStatus,
} from "../../shared/types/live";
import { streamOauthAccounts } from "../databases/default";
import { createAdminHttpError } from "./admin-api";
import { resolveAppDatabase, toAppDatabase } from "./d1";
import type { VoicettDatabaseInput } from "./d1";
import { isRecord, readEnvString } from "./env";
import type { EnvRecord } from "./env";
import { assertLiveLegalConsentAccepted, getLiveLegalConsentState } from "./live-consent";
import { requestVoicettLiveJson } from "./live-delegation";
import { getRuntimeEnv } from "./runtime-env";
import { VoicettApiError } from "./voicett/auth";

const LIVE_WORKSPACE_ID_RE = /^ws_[a-f0-9]{16,64}$/;
const LIVE_SESSION_ID_RE = /^sess_[a-f0-9]{16,64}$/;

export interface LiveApiContext {
    event: H3Event;
    env: EnvRecord;
    user: {
        id: string;
        name: string;
        image: string | null;
    };
}

export interface LiveApiErrorFallback {
    error: string;
    message: string;
}

/**
 * Validates a Live workspace identifier (`ws_<hex>`), rejecting `discord:*` or traversal payloads.
 */
export function parseLiveWorkspaceId(raw: string | undefined): string {
    const id = (raw ?? "").trim();
    if (!LIVE_WORKSPACE_ID_RE.test(id)) {
        throw createAdminHttpError(400, "invalid_workspace_id", "Invalid workspace identifier.");
    }
    return id;
}

/**
 * Validates a Live OBS session identifier (`sess_<hex>`).
 */
export function parseLiveSessionId(raw: string | undefined): string {
    const id = (raw ?? "").trim();
    if (!LIVE_SESSION_ID_RE.test(id)) {
        throw createAdminHttpError(400, "invalid_session_id", "Invalid session identifier.");
    }
    return id;
}

/**
 * Lists non-secret OAuth connection metadata from D1 `stream_oauth_accounts` for `userId`.
 * Sealed access/refresh tokens are NEVER selected or returned to the browser.
 */
export async function listConnectedStreamAccounts(
    dbInput: VoicettDatabaseInput,
    userId: string,
): Promise<LiveConnectedAccount[]> {
    const db = toAppDatabase(dbInput);
    const rows = await db
        .select({
            accountId: streamOauthAccounts.accountId,
            provider: streamOauthAccounts.provider,
            providerAccountId: streamOauthAccounts.providerAccountId,
            scopes: streamOauthAccounts.scopes,
            expiresAt: streamOauthAccounts.expiresAt,
            updatedAt: streamOauthAccounts.updatedAt,
        })
        .from(streamOauthAccounts)
        .where(eq(streamOauthAccounts.userId, userId));

    const out: LiveConnectedAccount[] = [];
    for (const row of rows) {
        if (row.provider !== "twitch" && row.provider !== "google") {
            continue;
        }
        out.push({
            account_id: row.accountId,
            provider: row.provider,
            provider_account_id: row.providerAccountId,
            scopes: row.scopes,
            expires_at: row.expiresAt,
            updated_at: row.updatedAt,
        });
    }
    return out;
}

/**
 * Enforces broadcaster OAuth ownership in D1 BEFORE forwarding a livestream binding to Go
 * (Phase 3b audit Note B / Phase 3c audit H-1), preventing attackers from squatting on another
 * streamer's unlinked broadcaster ID, bypassing via empty/whitespace `role` or `enabled: false`,
 * or binding unsupported platforms/roles such as `discord` / `control` / `sink`.
 */
export async function assertOwnedStreamSourceBinding(
    dbInput: VoicettDatabaseInput | null,
    userId: string,
    payload: Record<string, unknown>,
): Promise<void> {
    const platform =
        typeof payload.platform === "string" ? payload.platform.trim().toLowerCase() : "";
    const rawRole = typeof payload.role === "string" ? payload.role.trim().toLowerCase() : "";
    const role = rawRole === "" ? "source" : rawRole;
    const externalId = typeof payload.external_id === "string" ? payload.external_id.trim() : "";

    if (role !== "source") {
        throw createAdminHttpError(
            400,
            "invalid_binding_role",
            "Only source bindings can be configured from Live TTS.",
        );
    }

    if (platform === "twitch") {
        if (!externalId) {
            throw createAdminHttpError(
                400,
                "invalid_external_id",
                "Twitch broadcaster identifier is required.",
            );
        }
        if (!dbInput) {
            throw createAdminHttpError(
                503,
                "database_unavailable",
                "Database binding unavailable.",
            );
        }
        const db = toAppDatabase(dbInput);
        const rows = await db
            .select({ accountId: streamOauthAccounts.accountId })
            .from(streamOauthAccounts)
            .where(
                and(
                    eq(streamOauthAccounts.userId, userId),
                    eq(streamOauthAccounts.provider, "twitch"),
                    eq(streamOauthAccounts.providerAccountId, externalId),
                ),
            )
            .limit(1);
        if (rows.length === 0) {
            throw createAdminHttpError(
                403,
                "twitch_account_not_linked",
                "You can only bind a Twitch broadcaster account linked to your session.",
            );
        }
        return;
    }

    if (platform === "youtube") {
        if (!externalId) {
            throw createAdminHttpError(
                400,
                "invalid_external_id",
                "YouTube channel identifier is required.",
            );
        }
        // Allow either an explicit BYO YouTube Data API key (16..128 non-whitespace chars) in
        // config_json OR a linked Google OAuth account.
        let hasByoApiKey = false;
        if (typeof payload.config_json === "string" && payload.config_json.trim()) {
            try {
                const parsed: unknown = JSON.parse(payload.config_json);
                if (isRecord(parsed) && typeof parsed.api_key === "string") {
                    const key = parsed.api_key.trim();
                    if (key.length >= 16 && key.length <= 128 && !/\s/.test(key)) {
                        hasByoApiKey = true;
                    }
                }
            } catch {
                // Invalid JSON is rejected downstream by Go with 400.
            }
        }
        if (hasByoApiKey) {
            return;
        }
        if (!dbInput) {
            throw createAdminHttpError(
                503,
                "database_unavailable",
                "Database binding unavailable.",
            );
        }
        const db = toAppDatabase(dbInput);
        const rows = await db
            .select({ accountId: streamOauthAccounts.accountId })
            .from(streamOauthAccounts)
            .where(
                and(
                    eq(streamOauthAccounts.userId, userId),
                    eq(streamOauthAccounts.provider, "google"),
                ),
            )
            .limit(1);
        if (rows.length === 0) {
            throw createAdminHttpError(
                403,
                "google_account_not_linked",
                "Connect a Google account or provide your own YouTube API key to enable YouTube chat.",
            );
        }
        return;
    }

    throw createAdminHttpError(
        403,
        "unsupported_binding_platform",
        "Only Twitch and YouTube bindings can be configured from Live TTS.",
    );
}

export function mapLiveUpstreamError(err: unknown, fallback: LiveApiErrorFallback): never {
    if (err instanceof HTTPError) {
        throw err;
    }
    if (err instanceof VoicettApiError) {
        const safeStatus =
            err.status === 400 ||
            err.status === 403 ||
            err.status === 404 ||
            err.status === 409 ||
            err.status === 429 ||
            err.status === 503
                ? err.status
                : 502;
        const safeMessage = safeStatus >= 500 ? fallback.message : err.message || fallback.message;
        throw createAdminHttpError(safeStatus, err.code || fallback.error, safeMessage);
    }
    throw createAdminHttpError(502, fallback.error, fallback.message);
}

export interface LiveApiHandlerOptions {
    allowWithoutLegalConsent?: boolean;
}

/**
 * Wraps Live BFF API handlers with authenticated Better Auth session verification,
 * strict non-cacheable / no-referrer privacy headers, material legal re-consent enforcement
 * on mutating (`POST`/`PATCH`/`PUT`) routes, and sanitized Go upstream error mapping.
 */
export function defineLiveApiHandler<T>(
    fn: (ctx: LiveApiContext) => Promise<T>,
    fallbackError: LiveApiErrorFallback,
    options?: LiveApiHandlerOptions,
) {
    return defineHandler(async (event) => {
        event.res.headers.set("Cache-Control", "private, no-store");
        event.res.headers.set("Referrer-Policy", "no-referrer");
        event.res.headers.set("X-Robots-Tag", "noindex, nofollow");
        event.res.headers.set("X-Content-Type-Options", "nosniff");

        const env = getRuntimeEnv(event);
        const auth = await requireAuth(event);
        const userId = typeof auth.user?.id === "string" ? auth.user.id.trim() : "";
        if (!userId) {
            throw createAdminHttpError(401, "unauthorized", "Authentication required.");
        }

        const user = {
            id: userId,
            name: typeof auth.user?.name === "string" ? auth.user.name : "",
            image: typeof auth.user?.image === "string" ? auth.user.image : null,
        };

        try {
            const method = (event.req.method || "GET").toUpperCase();
            const isConsentGatedMutation =
                !options?.allowWithoutLegalConsent &&
                (method === "POST" || method === "PATCH" || method === "PUT");
            if (isConsentGatedMutation) {
                const db = resolveAppDatabase(env);
                if (!db) {
                    throw createAdminHttpError(
                        503,
                        "database_unavailable",
                        "Database binding unavailable.",
                    );
                }
                await assertLiveLegalConsentAccepted(db, user.id);
            }
            return await fn({ event, env, user });
        } catch (err) {
            mapLiveUpstreamError(err, fallbackError);
        }
    });
}

export function liveProvidersEnabled(env: EnvRecord): { twitch: boolean; google: boolean } {
    return {
        twitch: Boolean(
            readEnvString(env, "AUTH_TWITCH_CLIENT_ID") &&
            readEnvString(env, "AUTH_TWITCH_CLIENT_SECRET"),
        ),
        google: Boolean(
            readEnvString(env, "AUTH_GOOGLE_CLIENT_ID") &&
            readEnvString(env, "AUTH_GOOGLE_CLIENT_SECRET"),
        ),
    };
}

/**
 * Loads non-secret Live profile metadata (connected OAuth accounts, enabled providers, legal consent)
 * from D1 for the authenticated broadcaster.
 */
export async function loadLiveProfile(
    env: EnvRecord,
    user: LiveApiContext["user"],
): Promise<LiveMeResponse> {
    const db = resolveAppDatabase(env);
    if (!db) {
        throw createAdminHttpError(503, "database_unavailable", "Database binding unavailable.");
    }
    const [connectedAccounts, legalConsent] = await Promise.all([
        listConnectedStreamAccounts(db, user.id),
        getLiveLegalConsentState(db, user.id),
    ]);
    return {
        user,
        connected_accounts: connectedAccounts,
        providers_enabled: liveProvidersEnabled(env),
        legal_consent: legalConsent,
    };
}

/**
 * Defensively strips plaintext `obs_token` from session lists on read endpoints so
 * one-time tokens can never leak into read responses or SSR payloads.
 */
export function stripObsTokensFromSessions(
    sessions: readonly LiveSession[] | undefined,
): LiveSession[] {
    return (sessions ?? []).map(({ obs_token: _redacted, ...rest }) => rest);
}

/**
 * Aggregates sessions, bindings, reading dictionary, and live status for a single workspace
 * in parallel inside the Worker so clients avoid 4-way HTTP waterfalls.
 * Plaintext `obs_token` is never returned on read endpoints and is stripped defensively.
 */
export async function loadLiveWorkspaceBundle(
    env: EnvRecord,
    userId: string,
    workspaceId: string,
): Promise<LiveWorkspaceBundle> {
    const claims = { sub: userId, workspaceId, scope: "live:read" } as const;
    const [sessionsRes, bindingsRes, dictRes, statusRes] = await Promise.all([
        requestVoicettLiveJson<{ sessions: LiveSession[] }>(
            env,
            `/v1/live/workspaces/${workspaceId}/sessions`,
            claims,
            { method: "GET" },
        ),
        requestVoicettLiveJson<{ bindings: LiveBinding[] }>(
            env,
            `/v1/live/workspaces/${workspaceId}/bindings`,
            claims,
            { method: "GET" },
        ),
        requestVoicettLiveJson<{ entries: LiveDictEntry[] }>(
            env,
            `/v1/live/workspaces/${workspaceId}/dict`,
            claims,
            { method: "GET" },
        ),
        requestVoicettLiveJson<LiveWorkspaceStatus>(
            env,
            `/v1/live/workspaces/${workspaceId}/status`,
            claims,
            { method: "GET" },
        ),
    ]);

    return {
        workspace_id: workspaceId,
        sessions: stripObsTokensFromSessions(sessionsRes.sessions),
        bindings: bindingsRes.bindings ?? [],
        entries: dictRes.entries ?? [],
        status: statusRes ?? null,
    };
}
