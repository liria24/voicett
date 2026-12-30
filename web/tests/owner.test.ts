import { beforeEach, describe, expect, test } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import type { FetchLike } from "../server/utils/http-client";
import {
    extractUserDiscordId,
    isBotOwner,
    resetOwnerCacheForTest,
    resolveBotOwnerIds,
} from "../server/utils/owner";

function jsonResponse(body: unknown, status = 200): Response {
    return new Response(JSON.stringify(body), {
        status,
        headers: { "Content-Type": "application/json" },
    });
}

describe("Bot owner resolution", () => {
    beforeEach(() => {
        resetOwnerCacheForTest();
    });

    test("queries voicett /v1/admin/owners via OIDC binding and caches for 60s", async () => {
        let calls = 0;
        const mockFetch: FetchLike = async (_url, init) => {
            calls++;
            const authHeader = new Headers(init?.headers).get("Authorization");
            expect(authHeader).toBe("Bearer mock-oidc-jwt");
            return jsonResponse({
                timestamp: "2026-12-23T00:00:00Z",
                application_id: "111",
                owner_ids: ["100000000000000001", "100000000000000002"],
                synced: true,
            });
        };

        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: {
                getToken: async () => "mock-oidc-jwt",
            },
        };

        const r1 = await resolveBotOwnerIds(env, { nowMs: 1_000, fetchImpl: mockFetch });
        expect(r1.source).toBe("voicett");
        expect(r1.ids.has("100000000000000001")).toBe(true);
        expect(r1.ids.has("100000000000000002")).toBe(true);
        expect(r1.ids.has("999999999999999999")).toBe(false);
        expect(calls).toBe(1);

        // Cached within 60s window
        const r2 = await resolveBotOwnerIds(env, { nowMs: 30_000, fetchImpl: mockFetch });
        expect(r2.source).toBe("cache");
        expect(calls).toBe(1);

        // Re-fetches after 60s TTL
        const r3 = await resolveBotOwnerIds(env, { nowMs: 62_000, fetchImpl: mockFetch });
        expect(r3.source).toBe("voicett");
        expect(calls).toBe(2);
    });

    test("falls back to OWNER_USER_IDS when voicett backend is unreachable", async () => {
        const failingFetch: FetchLike = async () => {
            throw new Error("connection refused");
        };
        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            OWNER_USER_IDS: "555555555555555555, 666666666666666666",
            VOICETT_OIDC: {
                getToken: async () => "mock-oidc-jwt",
            },
        };

        expect(await isBotOwner(env, "555555555555555555", { fetchImpl: failingFetch })).toBe(true);
        expect(await isBotOwner(env, "999999999999999999", { fetchImpl: failingFetch })).toBe(
            false,
        );
    });

    test("fails closed when backend fails and OWNER_USER_IDS is empty", async () => {
        const failingFetch: FetchLike = async () => new Response("error", { status: 503 });
        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: {
                getToken: async () => "mock-oidc-jwt",
            },
        };

        expect(await isBotOwner(env, "100000000000000001", { fetchImpl: failingFetch })).toBe(
            false,
        );
    });

    test("SEC-05: extractUserDiscordId reads explicit discordId only and never falls back to synthetic email prefix", () => {
        expect(
            extractUserDiscordId({
                discordId: "123456789012345678",
                email: "999999999999999999@users.discord.invalid",
            }),
        ).toBe("123456789012345678");
        expect(
            extractUserDiscordId({
                discordId: null,
                email: "123456789012345678@users.discord.invalid",
            }),
        ).toBe("");
        expect(
            extractUserDiscordId({
                discordId: "",
                email: "123456789012345678@users.discord.invalid",
            }),
        ).toBe("");
        expect(
            extractUserDiscordId({
                email: "123456789012345678@users.discord.invalid",
            }),
        ).toBe("");
    });
});
