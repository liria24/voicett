import { resolveRawD1Binding } from "./d1";
import type { D1DatabaseLike } from "./d1";
import type { EnvRecord } from "./env";
import type { FetchLike } from "./http-client";
import { parseCookieValue } from "./invite-oauth";
import { isBotOwner } from "./owner";
import { normalizeProbePathname } from "./security/request";

export type OwnerOnlyRouteKind = "admin_page" | "admin_api" | "mcp" | "oauth_page" | "oauth_api";

/**
 * Classifies paths belonging strictly to the Bot Owner security boundary (C3).
 * Normalizes percent-encoding, backslashes, fragments, and dot-segments before matching.
 */
export function classifyOwnerOnlyRoute(pathname: string): OwnerOnlyRouteKind | null {
    const normalized = normalizeProbePathname(pathname).toLowerCase();
    if (normalized === "/admin" || normalized.startsWith("/admin/")) {
        return "admin_page";
    }
    if (normalized === "/api/admin" || normalized.startsWith("/api/admin/")) {
        return "admin_api";
    }
    if (normalized === "/mcp" || normalized.startsWith("/mcp/")) {
        return "mcp";
    }
    if (normalized === "/oauth" || normalized.startsWith("/oauth/")) {
        return "oauth_page";
    }
    if (normalized === "/api/auth/oauth2" || normalized.startsWith("/api/auth/oauth2/")) {
        return "oauth_api";
    }
    return null;
}

export interface AuthoritativeOwnerCheckResult {
    ok: boolean;
    discordId: string;
    reason?:
        | "missing_user_id"
        | "d1_unavailable"
        | "user_not_found"
        | "missing_discord_id"
        | "not_bot_owner";
}

const DISCORD_SNOWFLAKE_RE = /^\d{17,22}$/;
const DISCORD_USERNAME_RE = /^[A-Za-z0-9._-]{2,32}(?:#\d{4})?$/;

export function normalizeDiscordUsername(raw: unknown): string | null {
    if (typeof raw !== "string") {
        return null;
    }
    const trimmed = raw.trim().replace(/^@+/, "");
    if (!trimmed || !DISCORD_USERNAME_RE.test(trimmed)) {
        return null;
    }
    return trimmed;
}

interface D1UserOwnerRow {
    id: string;
    discord_id: string | null;
}

/**
 * Authoritatively syncs `user.discord_id` (and optional `user.discord_username`) server-side from
 * a Discord OAuth `account` row.
 *
 * Better Auth strips `user.additionalFields` marked `input: false` from `mapProfileToUser` output
 * (`parseAdditionalUserInputFromProviderProfile`), while `input: false` MUST stay enabled so
 * clients cannot forge `discordId` or `discordUsername` via `/api/auth/update-user`. Invoking
 * this helper from `databaseHooks.account.{create,update}.after` writes `user.discord_id` (and
 * `user.discord_username` when provided) solely from verified Discord OAuth accounts and refuses
 * to touch any user possessing a non-Discord provider row (C3).
 */
export async function syncDiscordUserIdFromAccount(
    d1: D1DatabaseLike,
    account: Record<string, unknown>,
    options?: { discordUsername?: string | null },
): Promise<boolean> {
    if (account.providerId !== "discord") {
        return false;
    }
    const userId = typeof account.userId === "string" ? account.userId.trim() : "";
    const discordId = typeof account.accountId === "string" ? account.accountId.trim() : "";
    if (!userId || !DISCORD_SNOWFLAKE_RE.test(discordId)) {
        return false;
    }
    const username = normalizeDiscordUsername(options?.discordUsername);
    if (username !== null) {
        const res = await d1
            .prepare(
                "UPDATE user SET discord_id = ?, discord_username = ? " +
                    "WHERE id = ? " +
                    "AND (discord_id IS NULL OR discord_id != ? OR discord_username IS NULL OR discord_username != ?) " +
                    "AND NOT EXISTS (SELECT 1 FROM account a WHERE a.user_id = user.id AND a.provider_id != 'discord')",
            )
            .bind(discordId, username, userId, discordId, username)
            .run();
        return (res.meta?.changes ?? 0) > 0;
    }
    const res = await d1
        .prepare(
            "UPDATE user SET discord_id = ? " +
                "WHERE id = ? " +
                "AND (discord_id IS NULL OR discord_id != ?) " +
                "AND NOT EXISTS (SELECT 1 FROM account a WHERE a.user_id = user.id AND a.provider_id != 'discord')",
        )
        .bind(discordId, userId, discordId)
        .run();
    return (res.meta?.changes ?? 0) > 0;
}

export interface AccountLinkCheckResult {
    ok: boolean;
    status?: "FORBIDDEN" | "SERVICE_UNAVAILABLE";
    code?: string;
    message?: string;
}

/**
 * Enforces strict mutual isolation between Bot Owner Discord accounts and Live streaming
 * accounts (`twitch` / `google`) in BOTH linking directions (SEC-01):
 * - Blocks linking `discord` onto any user that already owns a non-Discord provider row.
 * - Blocks linking a stream provider (`twitch` / `google`) onto any user that already has a
 *   non-empty `user.discord_id` or a `provider_id = 'discord'` account row.
 * Fails closed (`SERVICE_UNAVAILABLE`) whenever D1 is unavailable.
 */
export async function assertAccountLinkAllowed(
    d1: D1DatabaseLike | null | undefined,
    account: Record<string, unknown>,
): Promise<AccountLinkCheckResult> {
    const providerId = typeof account.providerId === "string" ? account.providerId.trim() : "";
    const userId = typeof account.userId === "string" ? account.userId.trim() : "";
    if (!userId) {
        return { ok: true };
    }

    const isDiscord = providerId === "discord";
    const isStreamProvider = providerId === "twitch" || providerId === "google";
    if (!isDiscord && !isStreamProvider) {
        return { ok: true };
    }

    if (!d1) {
        return {
            ok: false,
            status: "SERVICE_UNAVAILABLE",
            code: "AUTH_STORAGE_UNAVAILABLE",
            message: "Database binding unavailable.",
        };
    }

    if (isDiscord) {
        const existing = await d1
            .prepare(
                "SELECT provider_id FROM account WHERE user_id = ? AND provider_id != 'discord' LIMIT 1",
            )
            .bind(userId)
            .first<{ provider_id: string }>();
        if (existing) {
            return {
                ok: false,
                status: "FORBIDDEN",
                code: "DISCORD_LINK_DISALLOWED",
                message: "Discord cannot be linked to a Live TTS broadcaster account.",
            };
        }
        return { ok: true };
    }

    const row = await d1
        .prepare(
            "SELECT " +
                "(SELECT 1 FROM user WHERE id = ? AND discord_id IS NOT NULL AND TRIM(discord_id) != '' LIMIT 1) AS has_discord_id, " +
                "(SELECT 1 FROM account WHERE user_id = ? AND provider_id = 'discord' LIMIT 1) AS has_discord_account",
        )
        .bind(userId, userId)
        .first<{ has_discord_id: number | null; has_discord_account: number | null }>();
    if (row?.has_discord_id || row?.has_discord_account) {
        return {
            ok: false,
            status: "FORBIDDEN",
            code: "LIVE_LINK_DISALLOWED",
            message: "Live TTS streaming providers cannot be linked to a Discord owner account.",
        };
    }
    return { ok: true };
}

export interface VerifiedRequestOwner {
    userId: string;
    discordId: string;
}

// Per-request WeakMap keyed on the unique H3Event instance (plain resolved values only; never
// shared across requests or storing Promises). Avoids duplicate live D1 `user` lookups after
// `05-owner-boundary.ts` already verified the same request against live D1 (PERF-03).
const verifiedEventOwners = new WeakMap<object, VerifiedRequestOwner>();

export function setVerifiedRequestOwner(event: object, owner: VerifiedRequestOwner): void {
    verifiedEventOwners.set(event, owner);
}

export function getVerifiedRequestOwner(event: object): VerifiedRequestOwner | null {
    return verifiedEventOwners.get(event) ?? null;
}

/**
 * Verifies Bot Owner authorization authoritatively against live D1 (bypassing stale 5m
 * signed `cookieCache`) and `isBotOwner()` (C3, H-5):
 * - Fails closed (`d1_unavailable`) whenever D1 is unavailable instead of trusting cookieCache.
 * - Requires a live `user` row with non-empty `discord_id` column (NO email-prefix fallback,
 *   so `UPDATE user SET discord_id = NULL` revokes owner access immediately).
 * - Callers that ALREADY fetched `user.discord_id` from live D1 in the same request (such as
 *   `lookupLiveD1SessionUser`) may pass `liveDiscordId` to skip a duplicate D1 read.
 */
export async function verifyAuthoritativeBotOwner(
    env: EnvRecord,
    user: Record<string, unknown>,
    options?: {
        d1?: D1DatabaseLike | null;
        liveDiscordId?: string | null;
        forceRefresh?: boolean;
        nowMs?: number;
        fetchImpl?: FetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<AuthoritativeOwnerCheckResult> {
    const userId = typeof user.id === "string" ? user.id.trim() : "";
    if (!userId) {
        return { ok: false, discordId: "", reason: "missing_user_id" };
    }

    let rawDiscordId: string | null;
    if (options?.liveDiscordId !== undefined) {
        rawDiscordId = options.liveDiscordId;
    } else {
        const d1 = options?.d1 !== undefined ? options.d1 : resolveRawD1Binding(env);
        if (!d1) {
            return { ok: false, discordId: "", reason: "d1_unavailable" };
        }

        let row: D1UserOwnerRow | null;
        try {
            row = await d1
                .prepare("SELECT id, discord_id FROM user WHERE id = ? LIMIT 1")
                .bind(userId)
                .first<D1UserOwnerRow>();
        } catch {
            return { ok: false, discordId: "", reason: "user_not_found" };
        }
        if (!row) {
            return { ok: false, discordId: "", reason: "user_not_found" };
        }
        rawDiscordId = row.discord_id;
    }

    const discordId = typeof rawDiscordId === "string" ? rawDiscordId.trim() : "";
    if (!discordId) {
        return { ok: false, discordId: "", reason: "missing_discord_id" };
    }

    const allowed = await isBotOwner(env, discordId, {
        nowMs: options?.nowMs,
        fetchImpl: options?.fetchImpl,
        forceRefresh: options?.forceRefresh,
        waitUntil: options?.waitUntil,
    });
    if (!allowed) {
        return { ok: false, discordId, reason: "not_bot_owner" };
    }

    return { ok: true, discordId };
}

/**
 * Extracts and HMAC-verifies the signed Better Auth session token cookie (`<token>.<base64sig>`).
 * Returns `null` when no Better Auth session cookie is present or the signature is invalid.
 */
export async function verifySignedSessionCookieToken(
    cookieHeader: string | null | undefined,
    cookieNames: readonly string[],
    secret: string,
): Promise<string | null> {
    if (!cookieHeader || !secret) {
        return null;
    }
    let rawSigned: string | undefined;
    for (const name of cookieNames) {
        rawSigned = parseCookieValue(cookieHeader, name);
        if (rawSigned) {
            break;
        }
    }
    if (!rawSigned) {
        return null;
    }
    const dotIdx = rawSigned.lastIndexOf(".");
    if (dotIdx <= 0 || dotIdx >= rawSigned.length - 1) {
        return null;
    }
    const token = rawSigned.slice(0, dotIdx);
    const sigB64 = rawSigned.slice(dotIdx + 1);
    let sigBytes: Uint8Array<ArrayBuffer>;
    try {
        const binary = atob(sigB64);
        const buf = new ArrayBuffer(binary.length);
        sigBytes = new Uint8Array(buf);
        for (let i = 0; i < binary.length; i++) {
            sigBytes[i] = binary.charCodeAt(i);
        }
    } catch {
        return null;
    }

    try {
        const encoder = new TextEncoder();
        const key = await crypto.subtle.importKey(
            "raw",
            encoder.encode(secret),
            { name: "HMAC", hash: "SHA-256" },
            false,
            ["verify"],
        );
        const valid = await crypto.subtle.verify("HMAC", key, sigBytes, encoder.encode(token));
        return valid ? token : null;
    } catch {
        return null;
    }
}

export interface LiveD1SessionUser {
    id: string;
    discordId: string | null;
    sessionId: string;
}

/**
 * Looks up an active, non-expired Better Auth session directly in D1 without invoking
 * `createAccessPolicyPlugin`'s mutating `before` hook (so non-owner Live sessions hitting an
 * owner boundary receive a clean `403` + security incident without being silently deleted, M-4).
 */
export async function lookupLiveD1SessionUser(
    d1: D1DatabaseLike,
    sessionToken: string,
    nowMs = Date.now(),
): Promise<LiveD1SessionUser | null> {
    const row = await d1
        .prepare(
            "SELECT s.id AS session_id, s.expires_at AS expires_at, u.id AS user_id, u.discord_id AS discord_id " +
                "FROM session s INNER JOIN user u ON u.id = s.user_id WHERE s.token = ? LIMIT 1",
        )
        .bind(sessionToken)
        .first<{
            session_id: string;
            expires_at: number;
            user_id: string;
            discord_id: string | null;
        }>();
    if (!row || !row.user_id || typeof row.expires_at !== "number") {
        return null;
    }
    // Better Auth `session.expires_at` is stored in Unix milliseconds.
    if (row.expires_at <= nowMs) {
        return null;
    }
    return {
        id: row.user_id,
        discordId: row.discord_id,
        sessionId: row.session_id,
    };
}

export type OwnerBoundaryDecision =
    | { action: "allow"; verifiedOwner?: VerifiedRequestOwner }
    | {
          action: "deny";
          status: 401 | 403;
          reason: string;
          routeKind: OwnerOnlyRouteKind;
          discordId: string;
      };

/**
 * Pure fail-closed boundary evaluator for `05-owner-boundary.ts` middleware (C3):
 * - Any authenticated non-owner session (e.g. Twitch/Google streamer) is strictly denied 403
 *   on `/admin/**`, `/api/admin/**`, `/mcp/**`, `/oauth/**`, and `/api/auth/oauth2/**`.
 * - Unauthenticated requests to `/api/auth/oauth2/consent` fail closed with 401.
 * - Unauthenticated requests to `/admin/**`, `/api/admin/**`, `/mcp/**`, `/oauth/**`,
 *   `/api/auth/oauth2/{authorize,token,register,...}` proceed to their dedicated auth guards.
 */
export async function evaluateOwnerBoundaryRequest(params: {
    pathname: string;
    env: EnvRecord;
    sessionUser: Record<string, unknown> | null;
    liveDiscordId?: string | null;
    sessionLookupFailed?: boolean;
    d1?: D1DatabaseLike | null;
    forceRefresh?: boolean;
    nowMs?: number;
    fetchImpl?: FetchLike;
    waitUntil?: (promise: Promise<unknown>) => void;
}): Promise<OwnerBoundaryDecision> {
    const routeKind = classifyOwnerOnlyRoute(params.pathname);
    if (!routeKind) {
        return { action: "allow" };
    }

    if (params.sessionLookupFailed) {
        return {
            action: "deny",
            status: 403,
            reason: "session_verification_failed",
            routeKind,
            discordId: "",
        };
    }

    if (params.sessionUser) {
        const verified = await verifyAuthoritativeBotOwner(params.env, params.sessionUser, {
            d1: params.d1,
            liveDiscordId: params.liveDiscordId,
            forceRefresh: params.forceRefresh,
            nowMs: params.nowMs,
            fetchImpl: params.fetchImpl,
            waitUntil: params.waitUntil,
        });
        if (!verified.ok) {
            return {
                action: "deny",
                status: 403,
                reason: verified.reason ?? "not_bot_owner",
                routeKind,
                discordId: verified.discordId,
            };
        }
        const userId =
            typeof params.sessionUser.id === "string" ? params.sessionUser.id.trim() : "";
        return {
            action: "allow",
            ...(userId ? { verifiedOwner: { userId, discordId: verified.discordId } } : {}),
        };
    }

    const normalized = normalizeProbePathname(params.pathname).toLowerCase();
    if (
        normalized === "/api/auth/oauth2/consent" ||
        normalized.startsWith("/api/auth/oauth2/consent/")
    ) {
        return {
            action: "deny",
            status: 401,
            reason: "unauthenticated",
            routeKind,
            discordId: "",
        };
    }

    return { action: "allow" };
}
