import { and, desc, eq, sql } from "drizzle-orm";
import { SecretEnv, seal, unseal } from "vite-hub/env";
import { runWithCloudflareEnv } from "vite-hub/env/server";
import type { ViteHubContext } from "vite-hub/runtime";
import { z } from "zod";

import { streamOauthAccounts } from "../databases/default";
import { readAffectedRows, resolveRawD1Binding, toAppDatabase } from "./d1";
import type { D1DatabaseLike, VoicettDatabaseInput } from "./d1";
import { isRecord, readEnvString } from "./env";
import type { EnvRecord } from "./env";
import { fetchJsonWithTimeout } from "./http-client";
import type { FetchLike } from "./http-client";

export type StreamOAuthProvider = "twitch" | "google";

const STREAM_TOKEN_SEAL_PURPOSE_PREFIX = "voicett:stream-oauth-token";
const TOKEN_REFRESH_LEAD_SECONDS = 5 * 60;
const TOKEN_REFRESH_TIMEOUT_MS = 8_000;

const TWITCH_TOKEN_URL = "https://id.twitch.tv/oauth2/token";
const GOOGLE_TOKEN_URL = "https://oauth2.googleapis.com/token";

const sealedTokenPayloadSchema = z.object({
    token: z.string().min(1),
    provider: z.enum(["twitch", "google"]),
    accountId: z.string().min(1),
});

export class StreamTokenError extends Error {
    readonly status: number;
    readonly code: string;

    constructor(status: number, code: string, message: string) {
        super(message);
        this.name = "StreamTokenError";
        this.status = status;
        this.code = code;
    }
}

export function isStreamOAuthProvider(value: unknown): value is StreamOAuthProvider {
    return value === "twitch" || value === "google";
}

export interface StreamTokenBinding {
    provider: StreamOAuthProvider;
    accountId: string;
}

function buildSealPurpose(binding: StreamTokenBinding): string {
    return `${STREAM_TOKEN_SEAL_PURPOSE_PREFIX}:${binding.provider}:${binding.accountId}`;
}

/**
 * Resolves encryption secrets strictly (M-6):
 * - If `STREAM_TOKEN_SEAL_SECRET` is configured, it MUST be >= 32 chars (never silently falls
 *   back to `VITEHUB_SECRET`, preserving key isolation during emergency session rotations).
 * - Optional `STREAM_TOKEN_SEAL_SECRET_PREVIOUS` (>= 32 chars) is appended for zero-downtime rotation.
 * - Falls back to `VITEHUB_SECRET` only when `STREAM_TOKEN_SEAL_SECRET` is completely unset.
 */
function resolveSealSecrets(env: EnvRecord): string[] {
    const primary = readEnvString(env, "STREAM_TOKEN_SEAL_SECRET");
    const previous = readEnvString(env, "STREAM_TOKEN_SEAL_SECRET_PREVIOUS");

    if (primary !== undefined) {
        if (primary.length < 32) {
            throw new StreamTokenError(
                503,
                "seal_secret_invalid",
                "STREAM_TOKEN_SEAL_SECRET must be at least 32 characters.",
            );
        }
        const secrets = [primary];
        if (previous !== undefined) {
            if (previous.length < 32) {
                throw new StreamTokenError(
                    503,
                    "seal_secret_invalid",
                    "STREAM_TOKEN_SEAL_SECRET_PREVIOUS must be at least 32 characters.",
                );
            }
            if (!secrets.includes(previous)) {
                secrets.push(previous);
            }
        }
        return secrets;
    }

    const vitehub = readEnvString(env, "VITEHUB_SECRET");
    if (vitehub && vitehub.length >= 32) {
        return [vitehub];
    }
    throw new StreamTokenError(
        503,
        "seal_secret_missing",
        "STREAM_TOKEN_SEAL_SECRET or VITEHUB_SECRET (>= 32 chars) is required.",
    );
}

function toCloudflareSealEnv(env: EnvRecord): EnvRecord {
    const secret = env.VITEHUB_SECRET;
    if (!(secret instanceof SecretEnv)) {
        return env;
    }
    return {
        ...env,
        VITEHUB_SECRET: secret.unseal(),
    };
}

/**
 * Encrypts an external OAuth access/refresh token via ViteHub's AES-GCM `seal()`,
 * binding `(provider, accountId)` into both the key-derivation purpose and authenticated payload (M-6).
 */
export async function sealStreamToken(
    env: EnvRecord,
    rawToken: string,
    binding: StreamTokenBinding,
    event?: ViteHubContext,
): Promise<string> {
    const trimmed = rawToken.trim();
    const accountId = binding.accountId.trim();
    if (!trimmed || !accountId) {
        throw new StreamTokenError(400, "empty_token", "Cannot seal empty OAuth token or account.");
    }
    const secrets = resolveSealSecrets(env);
    const primarySecret = secrets[0]!;
    const purpose = buildSealPurpose({ provider: binding.provider, accountId });
    const payload = { token: trimmed, provider: binding.provider, accountId };
    if (event) {
        return seal(purpose, payload, { event, secret: primarySecret });
    }
    return runWithCloudflareEnv(toCloudflareSealEnv(env), () =>
        seal(purpose, payload, { secret: primarySecret }),
    );
}

/**
 * Decrypts a sealed OAuth token and verifies its row-level `(provider, accountId)` AAD binding (M-6).
 */
export async function unsealStreamToken(
    env: EnvRecord,
    sealedToken: string,
    binding: StreamTokenBinding,
    event?: ViteHubContext,
): Promise<string> {
    const accountId = binding.accountId.trim();
    const secrets = resolveSealSecrets(env);
    const secretOpt = secrets.length === 1 ? secrets[0]! : secrets;
    const purpose = buildSealPurpose({ provider: binding.provider, accountId });
    const [err, payload] = event
        ? await unseal(purpose, sealedToken, {
              event,
              secret: secretOpt,
              schema: sealedTokenPayloadSchema,
          })
        : await runWithCloudflareEnv(toCloudflareSealEnv(env), () =>
              unseal(purpose, sealedToken, {
                  secret: secretOpt,
                  schema: sealedTokenPayloadSchema,
              }),
          );
    if (
        err !== undefined ||
        !payload ||
        payload.provider !== binding.provider ||
        payload.accountId !== accountId
    ) {
        throw new StreamTokenError(
            500,
            "unseal_failed",
            "Stored OAuth token could not be unsealed.",
        );
    }
    return payload.token;
}

export interface UpsertStreamOAuthAccountInput {
    accountId?: string;
    userId: string;
    provider: StreamOAuthProvider;
    providerAccountId: string;
    accessToken: string;
    refreshToken?: string;
    expiresAt: number; // Unix seconds
    scopes: string;
}

/**
 * Seals external Twitch/Google tokens and upserts them into D1 `stream_oauth_accounts`,
 * supporting partial access-token-only updates (preserving existing `sealed_refresh_token` on
 * Google re-auth when `refreshToken` is omitted, H-1) and incrementing `token_version`.
 */
export async function upsertSealedStreamOAuthAccount(
    env: EnvRecord,
    dbInput: VoicettDatabaseInput,
    input: UpsertStreamOAuthAccountInput,
    options?: { nowSec?: number; event?: ViteHubContext },
): Promise<{ accountId: string; expiresAt: number }> {
    const db = toAppDatabase(dbInput);
    const nowSec = options?.nowSec ?? Math.floor(Date.now() / 1000);
    const providerAccountId = input.providerAccountId.trim();
    const accountId = input.accountId?.trim() || `${input.provider}:${providerAccountId}`;
    const binding: StreamTokenBinding = { provider: input.provider, accountId };
    const expiresAt = Math.floor(input.expiresAt);
    const scopes = input.scopes.trim();
    const userId = input.userId.trim();

    const sealedAccessToken = await sealStreamToken(
        env,
        input.accessToken,
        binding,
        options?.event,
    );
    const trimmedRefresh = input.refreshToken?.trim() ?? "";

    if (!trimmedRefresh) {
        // Partial re-auth (e.g. Google omitting refresh_token): update existing row's access token.
        const updateRes = await db
            .update(streamOauthAccounts)
            .set({
                userId,
                sealedAccessToken,
                expiresAt,
                ...(scopes ? { scopes } : {}),
                tokenVersion: sql`${streamOauthAccounts.tokenVersion} + 1`,
                updatedAt: nowSec,
            })
            .where(
                and(
                    eq(streamOauthAccounts.provider, input.provider),
                    eq(streamOauthAccounts.providerAccountId, providerAccountId),
                ),
            );
        if (readAffectedRows(updateRes) === 0) {
            throw new StreamTokenError(
                400,
                "refresh_token_required",
                "Initial stream OAuth enrollment requires a refresh_token.",
            );
        }
        return { accountId, expiresAt };
    }

    const sealedRefreshToken = await sealStreamToken(env, trimmedRefresh, binding, options?.event);
    await db
        .insert(streamOauthAccounts)
        .values({
            accountId,
            userId,
            provider: input.provider,
            providerAccountId,
            sealedAccessToken,
            sealedRefreshToken,
            expiresAt,
            scopes,
            tokenVersion: 1,
            updatedAt: nowSec,
        })
        .onConflictDoUpdate({
            target: [streamOauthAccounts.provider, streamOauthAccounts.providerAccountId],
            set: {
                userId,
                sealedAccessToken,
                sealedRefreshToken,
                expiresAt,
                scopes,
                tokenVersion: sql`${streamOauthAccounts.tokenVersion} + 1`,
                updatedAt: nowSec,
            },
        });

    return { accountId, expiresAt };
}

interface ProviderRefreshOutput {
    accessToken: string;
    refreshToken?: string;
    expiresInSec: number;
    scopes?: string;
}

function readProviderOAuthCredentials(
    env: EnvRecord,
    provider: StreamOAuthProvider,
): { clientId: string; clientSecret: string } {
    if (provider === "twitch") {
        const clientId =
            readEnvString(env, "AUTH_TWITCH_CLIENT_ID") ?? readEnvString(env, "TWITCH_CLIENT_ID");
        const clientSecret =
            readEnvString(env, "AUTH_TWITCH_CLIENT_SECRET") ??
            readEnvString(env, "TWITCH_CLIENT_SECRET");
        if (!clientId || !clientSecret) {
            throw new StreamTokenError(
                503,
                "provider_not_configured",
                "Twitch OAuth client credentials are not configured.",
            );
        }
        return { clientId, clientSecret };
    }
    const clientId =
        readEnvString(env, "AUTH_GOOGLE_CLIENT_ID") ?? readEnvString(env, "GOOGLE_CLIENT_ID");
    const clientSecret =
        readEnvString(env, "AUTH_GOOGLE_CLIENT_SECRET") ??
        readEnvString(env, "GOOGLE_CLIENT_SECRET");
    if (!clientId || !clientSecret) {
        throw new StreamTokenError(
            503,
            "provider_not_configured",
            "Google OAuth client credentials are not configured.",
        );
    }
    return { clientId, clientSecret };
}

async function exchangeProviderRefreshToken(
    env: EnvRecord,
    provider: StreamOAuthProvider,
    refreshToken: string,
    fetchImpl: FetchLike,
): Promise<ProviderRefreshOutput> {
    const { clientId, clientSecret } = readProviderOAuthCredentials(env, provider);
    const endpoint = provider === "twitch" ? TWITCH_TOKEN_URL : GOOGLE_TOKEN_URL;
    const params = new URLSearchParams({
        grant_type: "refresh_token",
        refresh_token: refreshToken,
        client_id: clientId,
        client_secret: clientSecret,
    });

    const res = await fetchJsonWithTimeout(
        fetchImpl,
        endpoint,
        {
            method: "POST",
            headers: {
                "Content-Type": "application/x-www-form-urlencoded",
                Accept: "application/json",
                "User-Agent": "voicett-web-stream-tokens/1.0",
            },
            body: params.toString(),
        },
        TOKEN_REFRESH_TIMEOUT_MS,
        { swallowJsonError: true },
    );

    if (!res.ok) {
        const status = res.status === 400 || res.status === 401 ? 401 : 502;
        throw new StreamTokenError(
            status,
            status === 401 ? "refresh_token_revoked" : "provider_refresh_failed",
            `${provider} token refresh returned HTTP ${res.status}.`,
        );
    }

    if (
        !isRecord(res.data) ||
        typeof res.data.access_token !== "string" ||
        !res.data.access_token.trim()
    ) {
        throw new StreamTokenError(
            502,
            "provider_invalid_payload",
            `${provider} token refresh response omitted access_token.`,
        );
    }

    const expiresInSec =
        typeof res.data.expires_in === "number" &&
        Number.isFinite(res.data.expires_in) &&
        res.data.expires_in > 0
            ? Math.floor(res.data.expires_in)
            : provider === "twitch"
              ? 14_400
              : 3_600;

    let scopes: string | undefined;
    if (Array.isArray(res.data.scope)) {
        scopes = res.data.scope.filter((s): s is string => typeof s === "string").join(" ");
    } else if (typeof res.data.scope === "string") {
        scopes = res.data.scope.trim();
    }

    const nextRefresh =
        typeof res.data.refresh_token === "string" && res.data.refresh_token.trim().length > 0
            ? res.data.refresh_token.trim()
            : undefined;

    return {
        accessToken: res.data.access_token.trim(),
        refreshToken: nextRefresh,
        expiresInSec,
        scopes,
    };
}

export interface RefreshStreamTokenResult {
    accountId: string;
    provider: StreamOAuthProvider;
    providerAccountId: string;
    accessToken: string;
    expiresAt: number;
    scopes: string;
    tokenVersion: number;
    refreshed: boolean;
    casWinner: boolean;
}

/**
 * On-demand OAuth token resolver & optimistic-CAS refresher for Go stream sources (H4):
 * - Verifies `account_id` and `provider_account_id` match when both are supplied (L-2).
 * - Verifies owning `user` row still exists in D1 when raw D1 is available (L-2).
 * - Returns cached access token directly when `expires_at > now + 300s` (0 external calls).
 * - Handles single-use refresh token races (H-3): if upstream returns 400/401 because another
 *   isolate just rotated the token, re-reads D1 and returns the winner when `token_version`
 *   advanced and the winner is fresh.
 * - Writes atomically with `WHERE account_id = ? AND token_version = ?` and returns the winner
 *   on CAS conflict (`affectedRows === 0`) after verifying freshness.
 */
export async function refreshStreamOAuthToken(
    env: EnvRecord,
    dbInput: VoicettDatabaseInput,
    params: {
        provider: StreamOAuthProvider;
        accountId?: string;
        providerAccountId?: string;
        expectedUserId: string;
        force?: boolean;
    },
    options?: {
        nowSec?: number;
        fetchImpl?: FetchLike;
        event?: ViteHubContext;
        rawD1?: D1DatabaseLike | null;
    },
): Promise<RefreshStreamTokenResult> {
    const db = toAppDatabase(dbInput);
    const nowSec = options?.nowSec ?? Math.floor(Date.now() / 1000);
    const fetchImpl = options?.fetchImpl ?? fetch;

    const reqAccountId = params.accountId?.trim();
    const reqProviderAccountId = params.providerAccountId?.trim();
    const expectedUserId = params.expectedUserId.trim();
    if (!expectedUserId) {
        throw new StreamTokenError(
            400,
            "expected_user_id_required",
            "expected_user_id is required to refresh a stream OAuth token.",
        );
    }

    const loadRow = async () => {
        if (reqAccountId) {
            const rows = await db
                .select()
                .from(streamOauthAccounts)
                .where(
                    and(
                        eq(streamOauthAccounts.accountId, reqAccountId),
                        eq(streamOauthAccounts.provider, params.provider),
                    ),
                )
                .limit(1);
            const found = rows[0] ?? null;
            if (found && reqProviderAccountId && found.providerAccountId !== reqProviderAccountId) {
                throw new StreamTokenError(
                    400,
                    "account_identifier_mismatch",
                    "account_id and provider_account_id do not match.",
                );
            }
            return found;
        }
        if (reqProviderAccountId) {
            const rows = await db
                .select()
                .from(streamOauthAccounts)
                .where(
                    and(
                        eq(streamOauthAccounts.provider, params.provider),
                        eq(streamOauthAccounts.providerAccountId, reqProviderAccountId),
                    ),
                )
                .limit(1);
            return rows[0] ?? null;
        }
        if (params.provider === "google") {
            const rows = await db
                .select()
                .from(streamOauthAccounts)
                .where(
                    and(
                        eq(streamOauthAccounts.provider, "google"),
                        eq(streamOauthAccounts.userId, expectedUserId),
                    ),
                )
                .orderBy(desc(streamOauthAccounts.updatedAt))
                .limit(1);
            return rows[0] ?? null;
        }
        return null;
    };

    const loadRowByAccountId = async (accountId: string) => {
        const rows = await db
            .select()
            .from(streamOauthAccounts)
            .where(
                and(
                    eq(streamOauthAccounts.accountId, accountId),
                    eq(streamOauthAccounts.provider, params.provider),
                ),
            )
            .limit(1);
        return rows[0] ?? null;
    };

    const row = await loadRow();
    if (!row) {
        throw new StreamTokenError(404, "account_not_found", "Stream OAuth account was not found.");
    }
    if (row.userId !== expectedUserId) {
        throw new StreamTokenError(
            403,
            "owner_mismatch",
            "Stream OAuth account does not belong to the requesting workspace owner.",
        );
    }

    const rawD1 = options?.rawD1 !== undefined ? options.rawD1 : resolveRawD1Binding(env);
    if (rawD1) {
        const userRow = await rawD1
            .prepare("SELECT id FROM user WHERE id = ? LIMIT 1")
            .bind(row.userId)
            .first<{ id: string }>();
        if (!userRow) {
            throw new StreamTokenError(
                404,
                "account_owner_missing",
                "Owning user for stream OAuth account no longer exists.",
            );
        }
    }

    const binding: StreamTokenBinding = { provider: params.provider, accountId: row.accountId };

    if (!params.force && row.expiresAt > nowSec + TOKEN_REFRESH_LEAD_SECONDS) {
        const accessToken = await unsealStreamToken(
            env,
            row.sealedAccessToken,
            binding,
            options?.event,
        );
        return {
            accountId: row.accountId,
            provider: params.provider,
            providerAccountId: row.providerAccountId,
            accessToken,
            expiresAt: row.expiresAt,
            scopes: row.scopes,
            tokenVersion: row.tokenVersion,
            refreshed: false,
            casWinner: false,
        };
    }

    const currentRefreshToken = await unsealStreamToken(
        env,
        row.sealedRefreshToken,
        binding,
        options?.event,
    );

    let exchanged: ProviderRefreshOutput;
    try {
        exchanged = await exchangeProviderRefreshToken(
            env,
            params.provider,
            currentRefreshToken,
            fetchImpl,
        );
    } catch (err) {
        // H-3 / HIGH #2: Single-use refresh token rotation race — re-read strictly by row.accountId,
        // re-verify ownership (userId === expectedUserId), and require strictly greater tokenVersion.
        if (err instanceof StreamTokenError && err.code === "refresh_token_revoked") {
            const latest = await loadRowByAccountId(row.accountId);
            if (latest && latest.userId !== expectedUserId) {
                throw new StreamTokenError(
                    403,
                    "owner_mismatch",
                    "Stream OAuth account ownership changed during refresh.",
                );
            }
            if (
                latest &&
                latest.tokenVersion > row.tokenVersion &&
                latest.expiresAt > nowSec + TOKEN_REFRESH_LEAD_SECONDS
            ) {
                const winnerAccess = await unsealStreamToken(
                    env,
                    latest.sealedAccessToken,
                    { provider: params.provider, accountId: latest.accountId },
                    options?.event,
                );
                return {
                    accountId: latest.accountId,
                    provider: params.provider,
                    providerAccountId: latest.providerAccountId,
                    accessToken: winnerAccess,
                    expiresAt: latest.expiresAt,
                    scopes: latest.scopes,
                    tokenVersion: latest.tokenVersion,
                    refreshed: false,
                    casWinner: true,
                };
            }
        }
        throw err;
    }

    const nextExpiresAt = nowSec + exchanged.expiresInSec;
    const nextScopes = exchanged.scopes ?? row.scopes;
    const sealedNextAccess = await sealStreamToken(
        env,
        exchanged.accessToken,
        binding,
        options?.event,
    );
    const sealedNextRefresh = exchanged.refreshToken
        ? await sealStreamToken(env, exchanged.refreshToken, binding, options?.event)
        : row.sealedRefreshToken;

    const updateRes = await db
        .update(streamOauthAccounts)
        .set({
            sealedAccessToken: sealedNextAccess,
            sealedRefreshToken: sealedNextRefresh,
            expiresAt: nextExpiresAt,
            scopes: nextScopes,
            tokenVersion: row.tokenVersion + 1,
            updatedAt: nowSec,
        })
        .where(
            and(
                eq(streamOauthAccounts.accountId, row.accountId),
                eq(streamOauthAccounts.userId, expectedUserId),
                eq(streamOauthAccounts.tokenVersion, row.tokenVersion),
            ),
        );

    const affected = readAffectedRows(updateRes);
    if (affected === 0) {
        // Another concurrent isolate won the refresh CAS race (or ownership changed); re-read strictly
        // by row.accountId, re-verify owner, and confirm monotonic version + freshness (HIGH #2).
        const winner = await loadRowByAccountId(row.accountId);
        if (!winner) {
            throw new StreamTokenError(
                404,
                "account_not_found",
                "Stream OAuth account was removed during refresh.",
            );
        }
        if (winner.userId !== expectedUserId) {
            throw new StreamTokenError(
                403,
                "owner_mismatch",
                "Stream OAuth account ownership changed during refresh.",
            );
        }
        if (
            winner.tokenVersion <= row.tokenVersion ||
            winner.expiresAt <= nowSec + TOKEN_REFRESH_LEAD_SECONDS
        ) {
            throw new StreamTokenError(
                409,
                "refresh_conflict_stale",
                "Concurrent token refresh resulted in an expired or superseded token; retry.",
            );
        }
        const winnerAccess = await unsealStreamToken(
            env,
            winner.sealedAccessToken,
            { provider: params.provider, accountId: winner.accountId },
            options?.event,
        );
        return {
            accountId: winner.accountId,
            provider: params.provider,
            providerAccountId: winner.providerAccountId,
            accessToken: winnerAccess,
            expiresAt: winner.expiresAt,
            scopes: winner.scopes,
            tokenVersion: winner.tokenVersion,
            refreshed: false,
            casWinner: true,
        };
    }

    return {
        accountId: row.accountId,
        provider: params.provider,
        providerAccountId: row.providerAccountId,
        accessToken: exchanged.accessToken,
        expiresAt: nextExpiresAt,
        scopes: nextScopes,
        tokenVersion: row.tokenVersion + 1,
        refreshed: true,
        casWinner: false,
    };
}
