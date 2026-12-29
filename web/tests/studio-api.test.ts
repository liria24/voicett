import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { DatabaseSync } from "node:sqlite";

import { describe, expect, test } from "vitest";

import { upsertSealedStreamOAuthAccount } from "../server/utils/stream-tokens";
import {
    assertOwnedStreamSourceBinding,
    listConnectedStreamAccounts,
    mapStudioUpstreamError,
    parseStudioSessionId,
    parseStudioWorkspaceId,
} from "../server/utils/studio-api";
import { VoicettApiError } from "../server/utils/voicett/auth";
import { buildObsOverlayFragmentUrl } from "../shared/types/studio";
import { createSqliteD1 } from "./helpers/sqlite-d1";

const TEST_SEAL_SECRET = "0123456789abcdef0123456789abcdef0123456789abcdef";

function createStudioTestD1() {
    const sqlite = new DatabaseSync(":memory:");
    const d1 = createSqliteD1(sqlite);
    sqlite.exec(`
        CREATE TABLE user (
            id TEXT PRIMARY KEY NOT NULL,
            name TEXT NOT NULL,
            email TEXT NOT NULL,
            email_verified INTEGER NOT NULL DEFAULT 0,
            created_at INTEGER NOT NULL,
            updated_at INTEGER NOT NULL
        );
    `);
    const migrationSql = readFileSync(
        resolve(
            process.cwd(),
            "server/databases/default/migrations/20261229000000_stream_oauth_accounts/migration.sql",
        ),
        "utf8",
    );
    sqlite.exec(migrationSql);
    return { sqlite, d1 };
}

describe("Phase 3c Studio BFF validators, ownership guard, and OBS URL hygiene", () => {
    test("validates workspace & session IDs strictly and blocks discord:* / traversal", () => {
        expect(parseStudioWorkspaceId("ws_0123456789abcdef01234567")).toBe(
            "ws_0123456789abcdef01234567",
        );
        expect(parseStudioSessionId("sess_0123456789abcdef01234567")).toBe(
            "sess_0123456789abcdef01234567",
        );
        expect(() => parseStudioWorkspaceId("discord:123456789")).toThrow();
        expect(() => parseStudioWorkspaceId("../admin")).toThrow();
        expect(() => parseStudioSessionId("sess_bad/path")).toThrow();
    });

    test("builds OBS overlay URLs placing token strictly in fragment (#token=)", () => {
        const url = buildObsOverlayFragmentUrl("https://voicett.liria.me/", "abc123token");
        expect(url).toBe("https://voicett.liria.me/overlay/v1#token=abc123token");
        expect(url).not.toContain("?token=");
    });

    test("enforces D1 OAuth ownership before binding Twitch/YouTube sources (Note B) and strips sealed tokens on read", async () => {
        const { sqlite, d1 } = createStudioTestD1();
        const nowSec = 1_800_000_000;
        const nowMs = nowSec * 1000;
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at) VALUES (?, ?, ?, 1, ?, ?)",
            )
            .run("usr_alice", "Alice", "alice@users.twitch.invalid", nowMs, nowMs);
        sqlite
            .prepare(
                "INSERT INTO user (id, name, email, email_verified, created_at, updated_at) VALUES (?, ?, ?, 1, ?, ?)",
            )
            .run("usr_bob", "Bob", "bob@users.twitch.invalid", nowMs, nowMs);

        const env = { DB: d1, STREAM_TOKEN_SEAL_SECRET: TEST_SEAL_SECRET };
        await upsertSealedStreamOAuthAccount(
            env,
            d1,
            {
                userId: "usr_alice",
                provider: "twitch",
                providerAccountId: "1001",
                accessToken: "secret_access",
                refreshToken: "secret_refresh",
                expiresAt: nowSec + 3600,
                scopes: "openid user:read:chat",
            },
            { nowSec },
        );

        // listConnectedStreamAccounts must return safe metadata only (zero token strings).
        const accounts = await listConnectedStreamAccounts(d1, "usr_alice");
        expect(accounts).toHaveLength(1);
        expect(accounts[0]?.provider_account_id).toBe("1001");
        expect(JSON.stringify(accounts)).not.toContain("secret_access");
        expect(JSON.stringify(accounts)).not.toContain("secret_refresh");

        // Alice can bind her own linked Twitch broadcaster ID.
        await expect(
            assertOwnedStreamSourceBinding(d1, "usr_alice", {
                platform: "twitch",
                external_id: "1001",
                role: "source",
                enabled: true,
            }),
        ).resolves.toBeUndefined();

        // Bob MUST be blocked with 403 when trying to bind Alice's Twitch ID (Note B).
        await expect(
            assertOwnedStreamSourceBinding(d1, "usr_bob", {
                platform: "twitch",
                external_id: "1001",
                role: "source",
                enabled: true,
            }),
        ).rejects.toMatchObject({ status: 403 });

        // Empty or whitespace `role` MUST NOT bypass the ownership check (H-1).
        await expect(
            assertOwnedStreamSourceBinding(d1, "usr_bob", {
                platform: "twitch",
                external_id: "1001",
                role: "",
                enabled: true,
            }),
        ).rejects.toMatchObject({ status: 403 });
        await expect(
            assertOwnedStreamSourceBinding(d1, "usr_bob", {
                platform: "twitch",
                external_id: "1001",
                role: "   ",
                enabled: true,
            }),
        ).rejects.toMatchObject({ status: 403 });

        // Disabled bindings MUST still enforce ownership so attackers cannot squat.
        await expect(
            assertOwnedStreamSourceBinding(d1, "usr_bob", {
                platform: "twitch",
                external_id: "1001",
                role: "source",
                enabled: false,
            }),
        ).rejects.toMatchObject({ status: 403 });

        // Non-source roles (`control`, `sink`) and `discord` platform MUST be rejected (H-1).
        await expect(
            assertOwnedStreamSourceBinding(d1, "usr_alice", {
                platform: "twitch",
                external_id: "1001",
                role: "control",
                enabled: true,
            }),
        ).rejects.toMatchObject({ status: 400 });
        await expect(
            assertOwnedStreamSourceBinding(d1, "usr_alice", {
                platform: "discord",
                external_id: "123456789012345678",
                role: "source",
                enabled: true,
            }),
        ).rejects.toMatchObject({ status: 403 });

        // YouTube source without Google OAuth or BYO api_key MUST be blocked with 403.
        await expect(
            assertOwnedStreamSourceBinding(d1, "usr_bob", {
                platform: "youtube",
                external_id: "UC12345",
                role: "source",
                enabled: true,
            }),
        ).rejects.toMatchObject({ status: 403 });

        // Trivial short BYO api_key ("x") MUST NOT bypass YouTube ownership check.
        await expect(
            assertOwnedStreamSourceBinding(d1, "usr_bob", {
                platform: "youtube",
                external_id: "UC12345",
                role: "source",
                enabled: true,
                config_json: JSON.stringify({ api_key: "x" }),
            }),
        ).rejects.toMatchObject({ status: 403 });

        // YouTube source WITH valid BYO api_key (>= 16 non-whitespace chars) succeeds.
        await expect(
            assertOwnedStreamSourceBinding(d1, "usr_bob", {
                platform: "youtube",
                external_id: "UC12345",
                role: "source",
                enabled: true,
                config_json: JSON.stringify({ api_key: "AIzaSyTestByoKey1234567890" }),
            }),
        ).resolves.toBeUndefined();
    });

    test("maps Go upstream errors cleanly without leaking 5xx internal error details", () => {
        expect(() =>
            mapStudioUpstreamError(new VoicettApiError(403, "forbidden", "access denied"), {
                error: "fallback",
                message: "Safe fallback",
            }),
        ).toThrow(/access denied/);

        expect(() =>
            mapStudioUpstreamError(new VoicettApiError(500, "db_err", "sqlite internal path"), {
                error: "fallback",
                message: "Safe fallback",
            }),
        ).toThrow(/Safe fallback/);
    });
});
