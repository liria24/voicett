import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { beforeEach, describe, expect, test } from "vitest";

import { signBetterAuthCookieValue } from "../server/utils/dev-local-auth";
import {
    resetInternalJwtCachesForTest,
    sha256HexUtf8,
    verifyBotSyncEs256Jwt,
} from "../server/utils/internal-jwt";
import {
    acquireVoicettLiveOidcToken,
    clearLiveAuthCacheForTest,
    mintLiveActorJwt,
    requestVoicettLiveJson,
    resolveLiveEndpointUrl,
    liveOidcAudience,
    verifyLiveActorJwt,
} from "../server/utils/live-delegation";
import { resetOwnerCacheForTest } from "../server/utils/owner";
import {
    assertAccountLinkAllowed,
    classifyOwnerOnlyRoute,
    evaluateOwnerBoundaryRequest,
    getVerifiedRequestOwner,
    lookupLiveD1SessionUser,
    setVerifiedRequestOwner,
    syncDiscordUserIdFromAccount,
    verifyAuthoritativeBotOwner,
    verifySignedSessionCookieToken,
} from "../server/utils/owner-boundary";
import {
    refreshStreamOAuthToken,
    sealStreamToken,
    unsealStreamToken,
    upsertSealedStreamOAuthAccount,
} from "../server/utils/stream-tokens";
import { openMigratedTestD1 } from "./helpers/sqlite-d1";
import { base64UrlEncode, encodeJsonBase64Url } from "./helpers/test-crypto";

function createMigratedTestD1() {
    const { sqlite, db } = openMigratedTestD1();
    return { sqlite, d1: db };
}

function bytesToPem(label: string, bytes: Uint8Array): string {
    let bin = "";
    for (const b of bytes) {
        bin += String.fromCharCode(b);
    }
    return `-----BEGIN ${label}-----\n${btoa(bin)}\n-----END ${label}-----`;
}

async function generateP256KeyPair(): Promise<{
    privateKey: CryptoKey;
    privateKeyPem: string;
    publicKeyPem: string;
}> {
    const pair = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, true, [
        "sign",
        "verify",
    ]);
    const pkcs8 = new Uint8Array(await crypto.subtle.exportKey("pkcs8", pair.privateKey));
    const spki = new Uint8Array(await crypto.subtle.exportKey("spki", pair.publicKey));
    return {
        privateKey: pair.privateKey,
        privateKeyPem: bytesToPem("PRIVATE KEY", pkcs8),
        publicKeyPem: bytesToPem("PUBLIC KEY", spki),
    };
}

async function signEs256Jwt(
    privateKey: CryptoKey,
    header: Record<string, unknown>,
    payload: Record<string, unknown>,
): Promise<string> {
    const signingInput = `${encodeJsonBase64Url(header)}.${encodeJsonBase64Url(payload)}`;
    const sigBuf = await crypto.subtle.sign(
        { name: "ECDSA", hash: "SHA-256" },
        privateKey,
        new TextEncoder().encode(signingInput),
    );
    return `${signingInput}.${base64UrlEncode(new Uint8Array(sigBuf))}`;
}

describe("Phase 3a C3 Owner Boundary, H4 Token CAS Refresh & C4 Live Delegation JWT", () => {
    const OWNER_DISCORD_ID = "111111111111111111";
    const TEST_SEAL_SECRET_1 = "test-stream-token-seal-secret-v1-0123456789abcdef";
    const TEST_SEAL_SECRET_2 = "test-stream-token-seal-secret-v2-fedcba9876543210";

    beforeEach(() => {
        resetOwnerCacheForTest();
        clearLiveAuthCacheForTest();
        resetInternalJwtCachesForTest();
    });

    test("C3 & M-5: normalizes double-encoding, fragments, backslashes, and dot-segments on owner-only routes", () => {
        expect(classifyOwnerOnlyRoute("/admin")).toBe("admin_page");
        expect(classifyOwnerOnlyRoute("/admin#section")).toBe("admin_page");
        expect(classifyOwnerOnlyRoute("//admin/security")).toBe("admin_page");
        expect(classifyOwnerOnlyRoute("/%61dmin/overview")).toBe("admin_page");
        expect(classifyOwnerOnlyRoute("/%2561dmin/overview")).toBe("admin_page");
        expect(classifyOwnerOnlyRoute("/x/%2e%2e/admin")).toBe("admin_page");
        expect(classifyOwnerOnlyRoute("/./admin")).toBe("admin_page");
        expect(classifyOwnerOnlyRoute("/api/admin/overview")).toBe("admin_api");
        expect(classifyOwnerOnlyRoute("/api%252fadmin/flags")).toBe("admin_api");
        expect(classifyOwnerOnlyRoute("/mcp")).toBe("mcp");
        expect(classifyOwnerOnlyRoute("//mcp/tools")).toBe("mcp");
        expect(classifyOwnerOnlyRoute("/oauth/consent")).toBe("oauth_page");
        expect(classifyOwnerOnlyRoute("/api/auth/oauth2/authorize")).toBe("oauth_api");
        expect(classifyOwnerOnlyRoute("/api/auth/oauth2/consent")).toBe("oauth_api");
        expect(classifyOwnerOnlyRoute("/api/auth/oauth2/token")).toBe("oauth_api");

        // Streamer/public routes must not be misclassified as owner-only.
        expect(classifyOwnerOnlyRoute("/live")).toBeNull();
        expect(classifyOwnerOnlyRoute("/live/login")).toBeNull();
        expect(classifyOwnerOnlyRoute("/api/live/workspaces")).toBeNull();
        expect(classifyOwnerOnlyRoute("/overlay/v1")).toBeNull();
        expect(classifyOwnerOnlyRoute("/uptime")).toBeNull();
        expect(classifyOwnerOnlyRoute("/changelog")).toBeNull();
    });

    test("C3, H-5 & M-4: blocks non-owner sessions with 403, fails closed without D1, drops email-prefix fallback, and verifies signed cookies against live D1 without deleting Live sessions", async () => {
        const { sqlite, d1 } = createMigratedTestD1();
        const nowMs = Date.now();
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, ?)",
            )
            .run(
                "user_owner",
                "Bot Owner",
                `${OWNER_DISCORD_ID}@users.discord.invalid`,
                nowMs,
                nowMs,
                OWNER_DISCORD_ID,
            );
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            )
            .run("user_twitch", "Streamer", "999@users.twitch.invalid", nowMs, nowMs);
        sqlite
            .prepare(
                "INSERT INTO session (id, expires_at, token, created_at, updated_at, user_id) VALUES (?, ?, ?, ?, ?, ?)",
            )
            .run(
                "sess_twitch",
                nowMs + 3_600_000,
                "twitch-session-tok-1",
                nowMs,
                nowMs,
                "user_twitch",
            );

        const env = {
            OWNER_USER_IDS: OWNER_DISCORD_ID,
            DB: d1,
        };

        // M-4: Verify signed Better Auth cookie + live D1 session lookup cleanly without mutating session.
        const cookieSecret = "super-secret-better-auth-cookie-key-0123456789";
        const signed = await signBetterAuthCookieValue("twitch-session-tok-1", cookieSecret);
        const extractedToken = await verifySignedSessionCookieToken(
            `voicett_locale=ja; better-auth.session_token=${signed}`,
            ["better-auth.session_token"],
            cookieSecret,
        );
        expect(extractedToken).toBe("twitch-session-tok-1");
        const liveSessionUser = await lookupLiveD1SessionUser(d1, extractedToken!, nowMs);
        expect(liveSessionUser).toEqual({
            id: "user_twitch",
            discordId: null,
            sessionId: "sess_twitch",
        });

        // Non-owner Twitch user gets 403 on EVERY owner-only surface.
        const streamerUser = {
            id: "user_twitch",
            name: "Streamer",
            email: "999@users.twitch.invalid",
        };
        for (const path of [
            "/admin",
            "/admin/security",
            "/api/admin/overview",
            "/mcp",
            "/oauth/consent",
            "/api/auth/oauth2/authorize",
            "/api/auth/oauth2/consent",
            "/api/auth/oauth2/token",
        ]) {
            const decision = await evaluateOwnerBoundaryRequest({
                pathname: path,
                env,
                sessionUser: streamerUser,
                d1,
            });
            expect(decision).toMatchObject({ action: "deny", status: 403 });
        }

        // Live session row must still exist untouched after 403 denials (M-4).
        const sessionStillPresent = sqlite
            .prepare("SELECT id FROM session WHERE id = ?")
            .get("sess_twitch");
        expect(sessionStillPresent).toBeTruthy();

        // H-5: Fail closed when D1 is unavailable (`d1: null`) — never trust cookieCache alone!
        const noD1Check = await verifyAuthoritativeBotOwner(
            { OWNER_USER_IDS: OWNER_DISCORD_ID },
            { id: "user_owner", discordId: OWNER_DISCORD_ID },
            { d1: null },
        );
        expect(noD1Check).toEqual({ ok: false, discordId: "", reason: "d1_unavailable" });

        // Legitimate Bot Owner passes and returns verifiedOwner for PERF-03 memoization.
        const ownerDecision = await evaluateOwnerBoundaryRequest({
            pathname: "/api/admin/overview",
            env,
            sessionUser: {
                id: "user_owner",
                discordId: OWNER_DISCORD_ID,
            },
            d1,
        });
        expect(ownerDecision).toEqual({
            action: "allow",
            verifiedOwner: {
                userId: "user_owner",
                discordId: OWNER_DISCORD_ID,
            },
        });

        // PERF-03: Request-scoped owner cache + liveDiscordId avoids redundant live D1 user queries.
        const reqKey = {};
        setVerifiedRequestOwner(reqKey, { userId: "user_owner", discordId: OWNER_DISCORD_ID });
        expect(getVerifiedRequestOwner(reqKey)).toEqual({
            userId: "user_owner",
            discordId: OWNER_DISCORD_ID,
        });
        let userQueries = 0;
        const countedD1 = {
            prepare(sql: string) {
                if (sql.includes("FROM user")) {
                    userQueries++;
                }
                return d1.prepare(sql);
            },
            batch: d1.batch.bind(d1),
        };
        const reusedCheck = await verifyAuthoritativeBotOwner(
            env,
            { id: "user_owner", discordId: OWNER_DISCORD_ID },
            { d1: countedD1, liveDiscordId: OWNER_DISCORD_ID },
        );
        expect(reusedCheck).toEqual({ ok: true, discordId: OWNER_DISCORD_ID });
        expect(userQueries).toBe(0);

        // H-5: Clearing ONLY `discord_id = NULL` (keeping `@users.discord.invalid` email intact!)
        // must immediately revoke owner access with ZERO email-prefix fallback!
        sqlite.prepare("UPDATE user SET discord_id = NULL WHERE id = ?").run("user_owner");
        const revokedCheck = await verifyAuthoritativeBotOwner(
            env,
            {
                id: "user_owner",
                discordId: OWNER_DISCORD_ID,
                email: `${OWNER_DISCORD_ID}@users.discord.invalid`,
            },
            { d1 },
        );
        expect(revokedCheck).toEqual({ ok: false, discordId: "", reason: "missing_discord_id" });

        sqlite.prepare("DELETE FROM user WHERE id = ?").run("user_owner");
        const deletedCheck = await verifyAuthoritativeBotOwner(
            env,
            { id: "user_owner", discordId: OWNER_DISCORD_ID },
            { d1 },
        );
        expect(deletedCheck).toEqual({ ok: false, discordId: "", reason: "user_not_found" });

        // Unauthenticated /api/auth/oauth2/consent fails closed 401; session error fails closed 403.
        expect(
            await evaluateOwnerBoundaryRequest({
                pathname: "/api/auth/oauth2/consent",
                env,
                sessionUser: null,
                d1,
            }),
        ).toMatchObject({ action: "deny", status: 401 });
        expect(
            await evaluateOwnerBoundaryRequest({
                pathname: "/admin",
                env,
                sessionUser: null,
                sessionLookupFailed: true,
                d1,
            }),
        ).toMatchObject({ action: "deny", status: 403 });
    });

    test("syncDiscordUserIdFromAccount and migration 0010 backfill pure-Discord owners without weakening C3/H-5", async () => {
        const { sqlite, d1 } = createMigratedTestD1();
        const nowMs = Date.now();

        // 1. Legacy pure-Discord owner row with `discord_id = NULL` (caused by Better Auth stripping `input: false` in `mapProfileToUser`).
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            )
            .run(
                "user_legacy_discord",
                "Legacy Owner",
                `${OWNER_DISCORD_ID}@users.discord.invalid`,
                nowMs,
                nowMs,
            );
        sqlite
            .prepare(
                "INSERT INTO account (id, account_id, provider_id, user_id, created_at, updated_at) VALUES (?, ?, 'discord', ?, ?, ?)",
            )
            .run("acc_legacy_discord", OWNER_DISCORD_ID, "user_legacy_discord", nowMs, nowMs);

        // 2. Pure-Discord user created via OAuth hook (`syncDiscordUserIdFromAccount`).
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            )
            .run(
                "user_new_discord",
                "New Owner",
                "222222222222222222@users.discord.invalid",
                nowMs,
                nowMs,
            );
        sqlite
            .prepare(
                "INSERT INTO account (id, account_id, provider_id, user_id, created_at, updated_at) VALUES (?, ?, 'discord', ?, ?, ?)",
            )
            .run("acc_new_discord", "222222222222222222", "user_new_discord", nowMs, nowMs);

        // 3. Live Twitch user (even if email were forged to `@users.discord.invalid` and `account_id` looked numeric).
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            )
            .run(
                "user_live_twitch",
                "Streamer",
                "333333333333333333@users.discord.invalid",
                nowMs,
                nowMs,
            );
        sqlite
            .prepare(
                "INSERT INTO account (id, account_id, provider_id, user_id, created_at, updated_at) VALUES (?, ?, 'twitch', ?, ?, ?)",
            )
            .run("acc_live_twitch", "333333333333333333", "user_live_twitch", nowMs, nowMs);

        // 4. Mixed-provider user (defensive: has both twitch and discord rows) MUST NOT be backfilled or synced.
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            )
            .run("user_mixed", "Mixed", "mixed@users.twitch.invalid", nowMs, nowMs);
        sqlite
            .prepare(
                "INSERT INTO account (id, account_id, provider_id, user_id, created_at, updated_at) VALUES (?, ?, 'twitch', ?, ?, ?)",
            )
            .run("acc_mixed_twitch", "99999", "user_mixed", nowMs, nowMs);
        sqlite
            .prepare(
                "INSERT INTO account (id, account_id, provider_id, user_id, created_at, updated_at) VALUES (?, ?, 'discord', ?, ?, ?)",
            )
            .run("acc_mixed_discord", OWNER_DISCORD_ID, "user_mixed", nowMs, nowMs);

        // 5. Invalid non-snowflake Discord `account_id` MUST NOT be backfilled.
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            )
            .run("user_bad_snowflake", "Bad", "bad@users.discord.invalid", nowMs, nowMs);
        sqlite
            .prepare(
                "INSERT INTO account (id, account_id, provider_id, user_id, created_at, updated_at) VALUES (?, ?, 'discord', ?, ?, ?)",
            )
            .run("acc_bad_snowflake", "not-a-snowflake", "user_bad_snowflake", nowMs, nowMs);

        // Test `syncDiscordUserIdFromAccount` hook helper first on `user_new_discord` and negative cases.
        expect(
            await syncDiscordUserIdFromAccount(
                d1,
                {
                    providerId: "discord",
                    userId: "user_new_discord",
                    accountId: "222222222222222222",
                },
                { discordUsername: "@liry24" },
            ),
        ).toBe(true);
        // Second call with the same Discord ID + username is an idempotent no-op (0 rows written).
        expect(
            await syncDiscordUserIdFromAccount(
                d1,
                {
                    providerId: "discord",
                    userId: "user_new_discord",
                    accountId: "222222222222222222",
                },
                { discordUsername: "liry24" },
            ),
        ).toBe(false);
        const syncedUsername = (
            sqlite
                .prepare("SELECT discord_username FROM user WHERE id = ?")
                .get("user_new_discord") as {
                discord_username: string | null;
            }
        ).discord_username;
        expect(syncedUsername).toBe("liry24");
        // Non-Discord providers, invalid snowflakes, and mixed-provider users are all refused.
        expect(
            await syncDiscordUserIdFromAccount(d1, {
                providerId: "twitch",
                userId: "user_live_twitch",
                accountId: OWNER_DISCORD_ID,
            }),
        ).toBe(false);
        expect(
            await syncDiscordUserIdFromAccount(
                d1,
                {
                    providerId: "discord",
                    userId: "user_mixed",
                    accountId: OWNER_DISCORD_ID,
                },
                { discordUsername: "forged_handle" },
            ),
        ).toBe(false);
        expect(
            await syncDiscordUserIdFromAccount(d1, {
                providerId: "discord",
                userId: "user_bad_snowflake",
                accountId: "not-a-snowflake",
            }),
        ).toBe(false);

        // Execute migration 0010 SQL against the pre-populated legacy rows.
        const migrationSql = readFileSync(
            resolve(
                import.meta.dirname,
                "../server/databases/default/migrations/20261229180000_backfill_owner_discord_id/migration.sql",
            ),
            "utf8",
        );
        sqlite.exec(migrationSql);

        const getDiscordId = (userId: string) =>
            (
                sqlite.prepare("SELECT discord_id FROM user WHERE id = ?").get(userId) as {
                    discord_id: string | null;
                }
            ).discord_id;

        expect(getDiscordId("user_legacy_discord")).toBe(OWNER_DISCORD_ID);
        expect(getDiscordId("user_new_discord")).toBe("222222222222222222");
        expect(getDiscordId("user_live_twitch")).toBeNull();
        expect(getDiscordId("user_mixed")).toBeNull();
        expect(getDiscordId("user_bad_snowflake")).toBeNull();

        // Backfilled legacy Discord owner immediately passes authoritative verification.
        const env = { OWNER_USER_IDS: OWNER_DISCORD_ID, DB: d1 };
        expect(
            await verifyAuthoritativeBotOwner(env, { id: "user_legacy_discord" }, { d1 }),
        ).toEqual({ ok: true, discordId: OWNER_DISCORD_ID });

        // H-5 invariant preserved: clearing `user.discord_id = NULL` STILL revokes access immediately
        // even though the `account(provider_id='discord')` row remains in D1!
        sqlite.prepare("UPDATE user SET discord_id = NULL WHERE id = ?").run("user_legacy_discord");
        expect(
            await verifyAuthoritativeBotOwner(env, { id: "user_legacy_discord" }, { d1 }),
        ).toEqual({ ok: false, discordId: "", reason: "missing_discord_id" });
    });

    test("H-2: binds SHA-256 request body hash (bh) and rejects cross-isolate D1 replays for stream-token-refresh", async () => {
        const { d1 } = createMigratedTestD1();
        const { privateKey, publicKeyPem } = await generateP256KeyPair();
        const nowMs = Date.UTC(2026, 11, 29, 8, 0, 0);
        const nowSec = Math.floor(nowMs / 1000);
        const rawBody = JSON.stringify({ provider: "twitch", provider_account_id: "42" });
        const bodyHash = await sha256HexUtf8(rawBody);

        const jwt = await signEs256Jwt(
            privateKey,
            { alg: "ES256", typ: "JWT" },
            {
                iss: "voicett-bot",
                aud: "voicett-web-sync",
                sub: "stream-token-refresh",
                bh: bodyHash,
                jti: "0123456789abcdef0123456789abcdef",
                iat: nowSec,
                exp: nowSec + 60,
            },
        );

        // Swapped request body must fail body_hash_mismatch BEFORE recording replay.
        const swappedHash = await sha256HexUtf8(
            JSON.stringify({ provider: "twitch", provider_account_id: "999", force: true }),
        );
        expect(
            await verifyBotSyncEs256Jwt(jwt, publicKeyPem, {
                nowMs,
                expectedSubject: "stream-token-refresh",
                expectedBodySha256Hex: swappedHash,
                maxTtlSec: 60,
                d1ReplayDb: d1,
            }),
        ).toEqual({ ok: false, reason: "body_hash_mismatch" });

        // First legitimate request succeeds and records jti atomically in D1.
        const first = await verifyBotSyncEs256Jwt(jwt, publicKeyPem, {
            nowMs,
            expectedSubject: "stream-token-refresh",
            expectedBodySha256Hex: bodyHash,
            maxTtlSec: 60,
            d1ReplayDb: d1,
        });
        expect(first.ok).toBe(true);

        // Simulate a completely different Cloudflare Workers isolate (clear in-memory Map):
        // D1 `internal_jwt_replays` MUST still reject the replayed JWT!
        resetInternalJwtCachesForTest();
        const replayOtherIsolate = await verifyBotSyncEs256Jwt(jwt, publicKeyPem, {
            nowMs: nowMs + 5000,
            expectedSubject: "stream-token-refresh",
            expectedBodySha256Hex: bodyHash,
            maxTtlSec: 60,
            d1ReplayDb: d1,
        });
        expect(replayOtherIsolate).toEqual({ ok: false, reason: "replayed_jti" });
    });

    test("H4, H-1, H-3 & M-6: row-bound AAD sealing, partial access-only updates, single-use refresh CAS recovery, and strict secret validation", async () => {
        const { sqlite, d1 } = createMigratedTestD1();
        const nowSec = 1_800_000_000;
        const nowMs = nowSec * 1000;
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at) VALUES (?, ?, ?, 1, ?, ?)",
            )
            .run("user_twitch", "Streamer", "42@users.twitch.invalid", nowMs, nowMs);

        const env = {
            DB: d1,
            STREAM_TOKEN_SEAL_SECRET: TEST_SEAL_SECRET_1,
            AUTH_TWITCH_CLIENT_ID: "twitch-client-id",
            AUTH_TWITCH_CLIENT_SECRET: "twitch-client-secret",
        };
        const binding = { provider: "twitch" as const, accountId: "twitch:broadcaster_42" };

        // M-6: Short misconfigured STREAM_TOKEN_SEAL_SECRET must fail loudly (never fall back to VITEHUB_SECRET).
        await expect(
            sealStreamToken(
                { STREAM_TOKEN_SEAL_SECRET: "too-short", VITEHUB_SECRET: TEST_SEAL_SECRET_1 },
                "tok",
                binding,
            ),
        ).rejects.toThrow(/at least 32 characters/);

        await upsertSealedStreamOAuthAccount(
            env,
            d1,
            {
                userId: "user_twitch",
                provider: "twitch",
                providerAccountId: "broadcaster_42",
                accessToken: "plain_access_v1",
                refreshToken: "plain_refresh_v1",
                expiresAt: nowSec + 3600,
                scopes: "openid user:read:chat",
            },
            { nowSec },
        );

        // Verify plaintext tokens are NEVER stored at rest and AAD prevents cross-row ciphertext swap (M-6).
        const rawRow = sqlite
            .prepare("SELECT * FROM stream_oauth_accounts WHERE provider_account_id = ?")
            .get("broadcaster_42") as Record<string, unknown>;
        expect(String(rawRow.sealed_access_token)).not.toContain("plain_access_v1");
        expect(String(rawRow.sealed_refresh_token)).not.toContain("plain_refresh_v1");
        await expect(
            unsealStreamToken(env, String(rawRow.sealed_access_token), {
                provider: "twitch",
                accountId: "twitch:attacker_99",
            }),
        ).rejects.toThrow(/could not be unsealed/);

        // H-1: Partial access-token-only update preserves existing sealed refresh token and increments token_version.
        await upsertSealedStreamOAuthAccount(
            env,
            d1,
            {
                userId: "user_twitch",
                provider: "twitch",
                providerAccountId: "broadcaster_42",
                accessToken: "plain_access_v1b",
                expiresAt: nowSec + 7200,
                scopes: "openid user:read:chat",
            },
            { nowSec: nowSec + 10 },
        );
        const afterPartial = sqlite
            .prepare(
                "SELECT sealed_access_token, sealed_refresh_token, token_version FROM stream_oauth_accounts WHERE account_id = ?",
            )
            .get("twitch:broadcaster_42") as {
            sealed_access_token: string;
            sealed_refresh_token: string;
            token_version: number;
        };
        expect(afterPartial.token_version).toBe(2);
        expect(await unsealStreamToken(env, afterPartial.sealed_access_token, binding)).toBe(
            "plain_access_v1b",
        );
        expect(await unsealStreamToken(env, afterPartial.sealed_refresh_token, binding)).toBe(
            "plain_refresh_v1",
        );

        // Secret rotation works seamlessly with STREAM_TOKEN_SEAL_SECRET_PREVIOUS.
        const rotatedEnv = {
            ...env,
            STREAM_TOKEN_SEAL_SECRET: TEST_SEAL_SECRET_2,
            STREAM_TOKEN_SEAL_SECRET_PREVIOUS: TEST_SEAL_SECRET_1,
        };
        expect(await unsealStreamToken(rotatedEnv, afterPartial.sealed_access_token, binding)).toBe(
            "plain_access_v1b",
        );

        // H-3: Single-use refresh token rotation race — Isolate A succeeds (bumping version 2 -> 3)
        // while Isolate B receives HTTP 400 invalid_grant from Twitch; Isolate B re-reads D1 and
        // returns winner's freshly rotated token (`casWinner: true`) instead of throwing 401!
        const winnerSealedAccess = await sealStreamToken(rotatedEnv, "winner_access_v3", binding);
        const winnerSealedRefresh = await sealStreamToken(rotatedEnv, "winner_refresh_v3", binding);
        const singleUseRaceRes = await refreshStreamOAuthToken(
            rotatedEnv,
            d1,
            {
                provider: "twitch",
                providerAccountId: "broadcaster_42",
                expectedUserId: "user_twitch",
                force: true,
            },
            {
                nowSec: nowSec + 7100,
                rawD1: d1,
                fetchImpl: async () => {
                    sqlite
                        .prepare(
                            "UPDATE stream_oauth_accounts SET sealed_access_token = ?, sealed_refresh_token = ?, expires_at = ?, token_version = 3, updated_at = ? WHERE account_id = ? AND token_version = 2",
                        )
                        .run(
                            winnerSealedAccess,
                            winnerSealedRefresh,
                            nowSec + 21_500,
                            nowSec + 7101,
                            "twitch:broadcaster_42",
                        );
                    return new Response(JSON.stringify({ error: "invalid_grant" }), {
                        status: 400,
                        headers: { "Content-Type": "application/json" },
                    });
                },
            },
        );
        expect(singleUseRaceRes.casWinner).toBe(true);
        expect(singleUseRaceRes.tokenVersion).toBe(3);
        expect(singleUseRaceRes.accessToken).toBe("winner_access_v3");

        // Cross-tenant confused-deputy attack MUST be rejected with 403 owner_mismatch.
        await expect(
            refreshStreamOAuthToken(
                rotatedEnv,
                d1,
                {
                    provider: "twitch",
                    providerAccountId: "broadcaster_42",
                    expectedUserId: "user_attacker",
                },
                { nowSec: nowSec + 7200, rawD1: d1 },
            ),
        ).rejects.toMatchObject({ status: 403, code: "owner_mismatch" });

        // L-2: Mismatched account_id and provider_account_id rejected with 400.
        await expect(
            refreshStreamOAuthToken(
                rotatedEnv,
                d1,
                {
                    provider: "twitch",
                    accountId: "twitch:broadcaster_42",
                    providerAccountId: "wrong_id",
                    expectedUserId: "user_twitch",
                },
                { nowSec: nowSec + 7200, rawD1: d1 },
            ),
        ).rejects.toThrow(/do not match/);

        // Phase 4: Google/YouTube token refresh resolves the owning user's Google account via expectedUserId
        // when providerAccountId is omitted (since YouTube bindings store UC... channel IDs, not Google sub).
        await upsertSealedStreamOAuthAccount(
            rotatedEnv,
            d1,
            {
                userId: "user_twitch",
                provider: "google",
                providerAccountId: "google_sub_999",
                accessToken: "google_access_live",
                refreshToken: "google_refresh_live",
                expiresAt: nowSec + 10_000,
                scopes: "openid https://www.googleapis.com/auth/youtube.readonly",
            },
            { nowSec: nowSec + 7200 },
        );
        const googleResolved = await refreshStreamOAuthToken(
            rotatedEnv,
            d1,
            {
                provider: "google",
                expectedUserId: "user_twitch",
            },
            { nowSec: nowSec + 7200, rawD1: d1 },
        );
        expect(googleResolved.provider).toBe("google");
        expect(googleResolved.providerAccountId).toBe("google_sub_999");
        expect(googleResolved.accessToken).toBe("google_access_live");

        // HIGH #2a: Cross-tenant TOCTOU during CAS conflict MUST throw 403 owner_mismatch and NEVER leak Bob's token!
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at) VALUES (?, ?, ?, 1, ?, ?)",
            )
            .run("user_bob", "Bob", "99@users.twitch.invalid", nowMs, nowMs);
        await upsertSealedStreamOAuthAccount(
            rotatedEnv,
            d1,
            {
                userId: "user_twitch",
                provider: "twitch",
                providerAccountId: "broadcaster_toctou",
                accessToken: "alice_stale_tok",
                refreshToken: "alice_refresh_tok",
                expiresAt: nowSec + 7200 - 10,
                scopes: "user:read:chat",
            },
            { nowSec: nowSec + 7200 },
        );
        await expect(
            refreshStreamOAuthToken(
                rotatedEnv,
                d1,
                {
                    provider: "twitch",
                    providerAccountId: "broadcaster_toctou",
                    expectedUserId: "user_twitch",
                    force: true,
                },
                {
                    nowSec: nowSec + 7200,
                    rawD1: d1,
                    fetchImpl: async () => {
                        // Simulate Bob linking the same provider_account_id while Alice's HTTP exchange is in flight.
                        await upsertSealedStreamOAuthAccount(
                            rotatedEnv,
                            d1,
                            {
                                userId: "user_bob",
                                provider: "twitch",
                                providerAccountId: "broadcaster_toctou",
                                accessToken: "bob_secret_access_tok",
                                refreshToken: "bob_secret_refresh_tok",
                                expiresAt: nowSec + 20_000,
                                scopes: "user:read:chat",
                            },
                            { nowSec: nowSec + 7201 },
                        );
                        return new Response(
                            JSON.stringify({
                                access_token: "alice_new_tok",
                                refresh_token: "alice_new_ref",
                                expires_in: 3600,
                            }),
                            { status: 200, headers: { "content-type": "application/json" } },
                        );
                    },
                },
            ),
        ).rejects.toMatchObject({ status: 403, code: "owner_mismatch" });

        // HIGH #2a-2: Same cross-tenant TOCTOU on invalid_grant catch path MUST also throw 403 owner_mismatch!
        await upsertSealedStreamOAuthAccount(
            rotatedEnv,
            d1,
            {
                userId: "user_twitch",
                provider: "twitch",
                providerAccountId: "broadcaster_toctou_revoked",
                accessToken: "alice_stale_tok2",
                refreshToken: "alice_refresh_tok2",
                expiresAt: nowSec + 7200 - 10,
                scopes: "user:read:chat",
            },
            { nowSec: nowSec + 7210 },
        );
        await expect(
            refreshStreamOAuthToken(
                rotatedEnv,
                d1,
                {
                    provider: "twitch",
                    providerAccountId: "broadcaster_toctou_revoked",
                    expectedUserId: "user_twitch",
                    force: true,
                },
                {
                    nowSec: nowSec + 7210,
                    rawD1: d1,
                    fetchImpl: async () => {
                        await upsertSealedStreamOAuthAccount(
                            rotatedEnv,
                            d1,
                            {
                                userId: "user_bob",
                                provider: "twitch",
                                providerAccountId: "broadcaster_toctou_revoked",
                                accessToken: "bob_secret_access_tok2",
                                refreshToken: "bob_secret_refresh_tok2",
                                expiresAt: nowSec + 20_000,
                                scopes: "user:read:chat",
                            },
                            { nowSec: nowSec + 7211 },
                        );
                        return new Response(JSON.stringify({ error: "invalid_grant" }), {
                            status: 400,
                            headers: { "content-type": "application/json" },
                        });
                    },
                },
            ),
        ).rejects.toMatchObject({ status: 403, code: "owner_mismatch" });

        // HIGH #2b: Omitted providerAccountId with two Google rows (G1 v2 revoked, G2 v1 valid)
        // MUST re-read strictly by G1's accountId and throw 401 refresh_token_revoked (never returning G2).
        await upsertSealedStreamOAuthAccount(
            rotatedEnv,
            d1,
            {
                userId: "user_twitch",
                provider: "google",
                providerAccountId: "google_sub_primary",
                accessToken: "google_primary_old",
                refreshToken: "google_primary_ref",
                expiresAt: nowSec + 7200 - 10,
                scopes: "openid https://www.googleapis.com/auth/youtube.readonly",
            },
            { nowSec: nowSec + 7300 },
        );
        // Bump G1 to token_version=2 and make it the most recently updated Google row.
        await upsertSealedStreamOAuthAccount(
            rotatedEnv,
            d1,
            {
                userId: "user_twitch",
                provider: "google",
                providerAccountId: "google_sub_primary",
                accessToken: "google_primary_v2_expired",
                refreshToken: "google_primary_ref_v2",
                expiresAt: nowSec + 7200 - 10,
                scopes: "openid https://www.googleapis.com/auth/youtube.readonly",
            },
            { nowSec: nowSec + 7400 },
        );
        // Meanwhile G2 (google_sub_999) still sits at token_version=1 with a valid expiresAt.
        const googleEnv = {
            ...rotatedEnv,
            AUTH_GOOGLE_CLIENT_ID: "google-client-id",
            AUTH_GOOGLE_CLIENT_SECRET: "google-client-secret",
        };
        await expect(
            refreshStreamOAuthToken(
                googleEnv,
                d1,
                {
                    provider: "google",
                    expectedUserId: "user_twitch",
                    force: true,
                },
                {
                    nowSec: nowSec + 7400,
                    rawD1: d1,
                    fetchImpl: async () =>
                        new Response(JSON.stringify({ error: "invalid_grant" }), {
                            status: 400,
                            headers: { "content-type": "application/json" },
                        }),
                },
            ),
        ).rejects.toMatchObject({ status: 401, code: "refresh_token_revoked" });
    });

    test("C4, M-1 & M-7: isolates VOICETT_LIVE_OIDC, prevents near-expiry over-caching & admin aud collision, and blocks path traversal", async () => {
        // Must refuse to fall back to admin VOICETT_OIDC binding!
        await expect(
            acquireVoicettLiveOidcToken({
                VOICETT_OIDC: { getToken: async () => "admin-jwt-must-not-be-used" },
            }),
        ).rejects.toThrow(/VOICETT_LIVE_OIDC/);

        // M-7: Refuse colliding LIVE_OIDC_AUDIENCE with admin audience.
        expect(() =>
            liveOidcAudience({ LIVE_OIDC_AUDIENCE: "https://voicett-api.internal" }),
        ).toThrow(/distinct from the admin OIDC audience/);

        // M-7: Near-expiry JWT (exp in 30s < 60s buffer) must NOT be cached for 60s past exp!
        const nowMs = Date.UTC(2026, 11, 29, 9, 0, 0);
        const nowSec = Math.floor(nowMs / 1000);
        const shortJwt = `${encodeJsonBase64Url({ alg: "ES256" })}.${encodeJsonBase64Url({ exp: nowSec + 30 })}.sig`;
        let mintCount = 0;
        const oidcEnv = {
            VOICETT_LIVE_OIDC: {
                getToken: async () => {
                    mintCount++;
                    return shortJwt;
                },
            },
        };
        await acquireVoicettLiveOidcToken(oidcEnv, { nowMs });
        await acquireVoicettLiveOidcToken(oidcEnv, { nowMs: nowMs + 1000 });
        expect(mintCount).toBe(2);

        // M-1: Strict URL normalization blocks traversal and encoded slashes.
        expect(() =>
            resolveLiveEndpointUrl(
                "https://api.voicett.example",
                "/v1/live/../../v1/admin/overview",
            ),
        ).toThrow(/canonical \/v1\/live/);
        expect(() =>
            resolveLiveEndpointUrl("https://api.voicett.example", "/v1/live/%2e%2e/admin"),
        ).toThrow(/canonical \/v1\/live/);
        expect(resolveLiveEndpointUrl("https://api.voicett.example", "/v1/live/workspaces")).toBe(
            "https://api.voicett.example/v1/live/workspaces",
        );

        // Full ES256 mint + verify + request round-trip.
        const { privateKeyPem, publicKeyPem } = await generateP256KeyPair();
        const env = {
            VOICETT_API_BASE_URL: "https://api.voicett.example",
            VOICETT_LIVE_OIDC: {
                getToken: async (opts?: { aud?: string }) => `live-oidc-for-${opts?.aud ?? "none"}`,
            },
            LIVE_DELEGATION_PRIVATE_KEY: privateKeyPem,
            LIVE_DELEGATION_KEY_ID: "live-2026-12",
        };
        const token = await mintLiveActorJwt(
            env,
            { sub: "user_twitch", workspaceId: "ws_stream_1", scope: "live:write" },
            { nowSec },
        );
        const verified = await verifyLiveActorJwt(token, publicKeyPem, { nowSec: nowSec + 10 });
        expect(verified.ok).toBe(true);

        let capturedAuth = "";
        let capturedActor = "";
        const res = await requestVoicettLiveJson<{ ok: boolean }>(
            env,
            "/v1/live/workspaces",
            { sub: "user_twitch", scope: "live:read" },
            {
                fetchImpl: async (_input, init) => {
                    const headers = new Headers(init?.headers);
                    capturedAuth = headers.get("authorization") ?? "";
                    capturedActor = headers.get("x-voicett-actor-token") ?? "";
                    return new Response(JSON.stringify({ ok: true }), {
                        status: 200,
                        headers: { "Content-Type": "application/json" },
                    });
                },
            },
        );
        expect(res.ok).toBe(true);
        expect(capturedAuth).toBe("Bearer live-oidc-for-https://voicett-live.internal");
        expect((await verifyLiveActorJwt(capturedActor, publicKeyPem)).ok).toBe(true);
    });

    test("SEC-01: enforces bidirectional account linking isolation between Discord and Live providers and fails closed without D1", async () => {
        const { sqlite, d1 } = createMigratedTestD1();
        const nowMs = Date.now();

        // Fail closed when D1 is unavailable.
        await expect(
            assertAccountLinkAllowed(null, { userId: "u1", providerId: "twitch" }),
        ).resolves.toMatchObject({ ok: false, code: "AUTH_STORAGE_UNAVAILABLE" });

        // Existing Discord owner user (discord_id set + discord account row).
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, ?)",
            )
            .run(
                "u_discord",
                "Owner",
                "owner@users.discord.invalid",
                nowMs,
                nowMs,
                OWNER_DISCORD_ID,
            );
        sqlite
            .prepare(
                "INSERT INTO account (id, account_id, provider_id, user_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
            )
            .run("acc_disc", OWNER_DISCORD_ID, "discord", "u_discord", nowMs, nowMs);

        // Existing Live user (Twitch account, no discord_id).
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            )
            .run("u_live", "Streamer", "123@users.twitch.invalid", nowMs, nowMs);
        sqlite
            .prepare(
                "INSERT INTO account (id, account_id, provider_id, user_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
            )
            .run("acc_tw", "tw_123", "twitch", "u_live", nowMs, nowMs);

        // Reverse direction (SEC-01): linking Twitch or Google onto a Discord user is BLOCKED.
        await expect(
            assertAccountLinkAllowed(d1, { userId: "u_discord", providerId: "twitch" }),
        ).resolves.toMatchObject({ ok: false, code: "LIVE_LINK_DISALLOWED" });
        await expect(
            assertAccountLinkAllowed(d1, { userId: "u_discord", providerId: "google" }),
        ).resolves.toMatchObject({ ok: false, code: "LIVE_LINK_DISALLOWED" });

        // Forward direction: linking Discord onto an existing Live user is BLOCKED.
        await expect(
            assertAccountLinkAllowed(d1, { userId: "u_live", providerId: "discord" }),
        ).resolves.toMatchObject({ ok: false, code: "DISCORD_LINK_DISALLOWED" });

        // Legitimate cross-stream link (Google onto Twitch Live user) is ALLOWED.
        await expect(
            assertAccountLinkAllowed(d1, { userId: "u_live", providerId: "google" }),
        ).resolves.toEqual({ ok: true });

        // Brand-new Discord account creation for a fresh user with no other providers is ALLOWED.
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at, discord_id) VALUES (?, ?, ?, 1, ?, ?, NULL)",
            )
            .run("u_fresh", "Fresh", "fresh@example.com", nowMs, nowMs);
        await expect(
            assertAccountLinkAllowed(d1, { userId: "u_fresh", providerId: "discord" }),
        ).resolves.toEqual({ ok: true });
    });

    test("WEB-BUG-02: partial re-auth without refresh token preserves existing custom account_id AAD and rejects cross-user overwrite", async () => {
        const { sqlite, d1 } = createMigratedTestD1();
        const nowSec = Math.floor(Date.now() / 1000);
        const nowMs = nowSec * 1000;
        const env = { DB: d1, STREAM_TOKEN_SEAL_SECRET: TEST_SEAL_SECRET_1 };

        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at) VALUES (?, ?, ?, 1, ?, ?)",
            )
            .run("u_alice", "Alice", "alice@users.google.invalid", nowMs, nowMs);
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at) VALUES (?, ?, ?, 1, ?, ?)",
            )
            .run("u_mallory", "Mallory", "mallory@users.google.invalid", nowMs, nowMs);

        // Initial full auth stores a custom account_id distinct from `google:sub_123`.
        await upsertSealedStreamOAuthAccount(
            env,
            d1,
            {
                accountId: "custom_acct_001",
                userId: "u_alice",
                provider: "google",
                providerAccountId: "sub_123",
                accessToken: "initial-access",
                refreshToken: "initial-refresh",
                expiresAt: nowSec + 3600,
                scopes: "youtube.readonly",
            },
            { nowSec },
        );

        // Partial re-auth omits refreshToken and omits custom accountId: must reuse `custom_acct_001` as AAD!
        const partialResult = await upsertSealedStreamOAuthAccount(
            env,
            d1,
            {
                userId: "u_alice",
                provider: "google",
                providerAccountId: "sub_123",
                accessToken: "rotated-access-2",
                refreshToken: "",
                expiresAt: nowSec + 7200,
                scopes: "youtube.readonly",
            },
            { nowSec: nowSec + 60 },
        );
        expect(partialResult.accountId).toBe("custom_acct_001");

        const readStoredTokens = async () => {
            const row = sqlite
                .prepare(
                    "SELECT account_id, user_id, sealed_access_token, sealed_refresh_token FROM stream_oauth_accounts WHERE provider = 'google' AND provider_account_id = 'sub_123'",
                )
                .get() as
                | {
                      account_id: string;
                      user_id: string;
                      sealed_access_token: string;
                      sealed_refresh_token: string;
                  }
                | undefined;
            expect(row).toBeDefined();
            const accessToken = await unsealStreamToken(env, row!.sealed_access_token, {
                provider: "google",
                accountId: row!.account_id,
            });
            const refreshToken = await unsealStreamToken(env, row!.sealed_refresh_token, {
                provider: "google",
                accountId: row!.account_id,
            });
            return {
                accountId: row!.account_id,
                userId: row!.user_id,
                accessToken,
                refreshToken,
            };
        };

        const loaded = await readStoredTokens();
        expect(loaded).toEqual({
            accountId: "custom_acct_001",
            userId: "u_alice",
            accessToken: "rotated-access-2",
            refreshToken: "initial-refresh",
        });

        // Cross-user partial re-auth must NEVER inherit or overwrite Alice's sealed tokens.
        await expect(
            upsertSealedStreamOAuthAccount(
                env,
                d1,
                {
                    userId: "u_mallory",
                    provider: "google",
                    providerAccountId: "sub_123",
                    accessToken: "mallory-access",
                    refreshToken: "",
                    expiresAt: nowSec + 7200,
                    scopes: "youtube.readonly",
                },
                { nowSec: nowSec + 120 },
            ),
        ).rejects.toThrow(/refresh_token/i);

        // Alice's record remains completely intact.
        const afterAttack = await readStoredTokens();
        expect(afterAttack).toEqual({
            accountId: "custom_acct_001",
            userId: "u_alice",
            accessToken: "rotated-access-2",
            refreshToken: "initial-refresh",
        });
    });

    test("buildTwitchOidcClaimsBodyOverride strips email claims from Twitch authorize URLs without affecting other providers", async () => {
        const { twitch } = await import("@better-auth/core/social-providers");
        const { buildTwitchOidcClaimsBodyOverride, TWITCH_ID_TOKEN_CLAIMS_JSON } =
            await import("../server/utils/twitch-oidc");

        const linkBody = { provider: "twitch", callbackURL: "/live", errorCallbackURL: "/live" };
        const patchedLink = buildTwitchOidcClaimsBodyOverride("/link-social", linkBody) as {
            provider: string;
            additionalParams?: Record<string, string>;
        } | null;
        expect(patchedLink?.additionalParams?.claims).toBe(TWITCH_ID_TOKEN_CLAIMS_JSON);

        const signInBody = {
            provider: "twitch",
            additionalParams: { force_verify: "true" },
        };
        const patchedSignIn = buildTwitchOidcClaimsBodyOverride("/sign-in/social", signInBody) as {
            additionalParams?: Record<string, string>;
        } | null;
        expect(patchedSignIn?.additionalParams).toEqual({
            force_verify: "true",
            claims: TWITCH_ID_TOKEN_CLAIMS_JSON,
        });

        // Non-twitch providers and unrelated paths stay untouched.
        const googleBody = { provider: "google", callbackURL: "/live" };
        expect(buildTwitchOidcClaimsBodyOverride("/link-social", googleBody)).toBeNull();
        expect(buildTwitchOidcClaimsBodyOverride("/sign-out", linkBody)).toBeNull();

        // Verify against real Better Auth Twitch provider: generated authorize URL has no email claims.
        const provider = twitch({
            clientId: "tw_client_test",
            clientSecret: "tw_secret_test",
            disableDefaultScope: true,
            scope: ["openid", "user:read:chat", "moderator:read:chat_settings"],
            claims: ["preferred_username", "picture"],
        });
        const authUrl = await provider.createAuthorizationURL({
            state: "state_123",
            codeVerifier: "verifier_123",
            redirectURI: "https://voicett.liria.me/api/auth/callback/twitch",
            additionalParams: patchedLink?.additionalParams,
        });
        const parsedClaims = JSON.parse(authUrl.searchParams.get("claims") ?? "{}") as {
            id_token?: Record<string, unknown>;
        };
        expect(parsedClaims.id_token).toEqual({
            preferred_username: null,
            picture: null,
        });
        expect(authUrl.searchParams.get("scope")).not.toContain("user:read:email");

        // End-to-end verification through Better Auth's HTTP dispatch + hooks.before pipeline.
        const { betterAuth } = await import("better-auth");
        const { createAuthMiddleware } = await import("better-auth/api");
        const auth = betterAuth({
            baseURL: "https://voicett.liria.me",
            secret: "test-secret-0123456789abcdef0123456789abcdef",
            socialProviders: {
                twitch: {
                    clientId: "tw_client_test",
                    clientSecret: "tw_secret_test",
                    disableDefaultScope: true,
                    scope: ["openid", "user:read:chat", "moderator:read:chat_settings"],
                    claims: ["preferred_username", "picture"],
                },
            },
            hooks: {
                before: createAuthMiddleware(async (ctx) => {
                    const patched = buildTwitchOidcClaimsBodyOverride(ctx.path, ctx.body);
                    if (patched) {
                        return { context: { body: patched } };
                    }
                }),
            },
        });
        const httpRes = await auth.handler(
            new Request("https://voicett.liria.me/api/auth/sign-in/social", {
                method: "POST",
                headers: {
                    "content-type": "application/json",
                    origin: "https://voicett.liria.me",
                },
                body: JSON.stringify({
                    provider: "twitch",
                    callbackURL: "/live",
                    errorCallbackURL: "/live/login",
                    additionalParams: {
                        claims: JSON.stringify({ id_token: { email: null } }),
                    },
                }),
            }),
        );
        expect(httpRes.status).toBe(200);
        const httpJson = await httpRes.json<{ url?: string }>();
        expect(httpJson.url).toBeTruthy();
        const httpUrl = new URL(httpJson.url!);
        expect(httpUrl.searchParams.get("scope")).toBe(
            "openid user:read:chat moderator:read:chat_settings",
        );
        expect(JSON.parse(httpUrl.searchParams.get("claims") ?? "{}")).toEqual({
            id_token: {
                preferred_username: null,
                picture: null,
            },
        });
    });

    test("extractOAuthQueryError normalizes both scalar and repeated Vue Router array query params", async () => {
        const { extractOAuthQueryError } = await import("../shared/utils/oauth-query");

        expect(extractOAuthQueryError(undefined)).toBe("");
        expect(extractOAuthQueryError("access_denied")).toBe("access_denied");
        expect(extractOAuthQueryError(["link_failed", "insufficient_scope"])).toBe(
            "insufficient_scope",
        );
        expect(extractOAuthQueryError(["oauth_failed", "access_denied"])).toBe("access_denied");
        expect(extractOAuthQueryError(["link_failed"])).toBe("link_failed");
    });

    test("live-voices codec round-trips providers and resolves VOICEVOX credits", async () => {
        const { creditAttributionForLiveVoiceKey, decodeLiveVoiceKey, encodeLiveVoiceKey } =
            await import("../shared/constants/live-voices");

        expect(encodeLiveVoiceKey("voicevox", "mei_normal", 3)).toBe("voicevox:3");
        expect(decodeLiveVoiceKey("voicevox:8")).toEqual({
            default_provider: "voicevox",
            default_voice_id: "mei_normal",
            default_style_id: 8,
        });
        expect(decodeLiveVoiceKey("chibi:yamato")).toEqual({
            default_provider: "chibi",
            default_voice_id: "yamato",
            default_style_id: 3,
        });
        expect(decodeLiveVoiceKey("openjtalk:takumi_happy")).toEqual({
            default_provider: "openjtalk",
            default_voice_id: "takumi_happy",
            default_style_id: 3,
        });
        expect(creditAttributionForLiveVoiceKey("voicevox:3")).toBe("VOICEVOX:ずんだもん");
        expect(creditAttributionForLiveVoiceKey("chibi:mio")).toBe("");
    });
});
