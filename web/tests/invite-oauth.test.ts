import { afterEach, describe, expect, test, vi } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import type { FetchLike } from "../server/utils/http-client";
import {
    INVITE_STATE_COOKIE_NAME,
    buildDiscordInviteUrl,
    buildInviteRedirectUri,
    createSignedInviteState,
    exchangeDiscordInviteCode,
    parseCookieValue,
    verifySignedInviteState,
} from "../server/utils/invite-oauth";
import { resolvePublicOrigin, resolveTrustedOrigins } from "../server/utils/origin";

describe("Discord invite OAuth & domain-agnostic origin", () => {
    const env: EnvRecord = {
        VITEHUB_SECRET: "test-vitehub-secret-0123456789abcdef0123456789",
        AUTH_DISCORD_CLIENT_ID: "123456789012345678",
        AUTH_DISCORD_CLIENT_SECRET: "discord-client-secret",
    };

    afterEach(() => {
        vi.useRealTimers();
    });

    test("seals and unseals invite state with VITEHUB_SECRET, rejects tampering/expiry, and supports key rotation", async () => {
        const baseMs = Date.UTC(2026, 11, 24, 0, 0, 0);
        vi.useFakeTimers();
        vi.setSystemTime(new Date(baseMs));
        const state = await createSignedInviteState(env);

        vi.setSystemTime(new Date(baseMs + 60_000));
        expect(await verifySignedInviteState(env, state, state)).toBe(true);
        // Mismatched cookie
        expect(await verifySignedInviteState(env, state, `${state}x`)).toBe(false);
        // Tampered sealed ciphertext (mutate a guaranteed non-padding payload char)
        const tamperIndex = state.length - 2;
        const flippedChar = state.charAt(tamperIndex) === "A" ? "B" : "A";
        const tampered = `${state.slice(0, tamperIndex)}${flippedChar}${state.slice(tamperIndex + 1)}`;
        expect(await verifySignedInviteState(env, tampered, tampered)).toBe(false);
        // Key rotation via VITEHUB_SECRET_PREVIOUS keeps in-flight invites valid
        const rotatedEnv: EnvRecord = {
            ...env,
            VITEHUB_SECRET: "rotated-vitehub-secret-9876543210fedcba987654",
            VITEHUB_SECRET_PREVIOUS: env.VITEHUB_SECRET,
        };
        expect(await verifySignedInviteState(rotatedEnv, state, state)).toBe(true);
        // Wrong secret without VITEHUB_SECRET_PREVIOUS fails closed
        const wrongSecretEnv: EnvRecord = {
            ...env,
            VITEHUB_SECRET: "unrelated-vitehub-secret-aaaaaaaaaaaaaaaaaaaa",
        };
        expect(await verifySignedInviteState(wrongSecretEnv, state, state)).toBe(false);
        // Expired (> 600s)
        vi.setSystemTime(new Date(baseMs + 700_000));
        expect(await verifySignedInviteState(env, state, state)).toBe(false);
    });

    test("resolves redirect_uri dynamically for domain migration without hardcoded host", () => {
        expect(buildInviteRedirectUri("https://voicett.liria.me/invite", env)).toBe(
            "https://voicett.liria.me/invite/callback",
        );
        expect(buildInviteRedirectUri("https://new-domain.example.com/invite", env)).toBe(
            "https://new-domain.example.com/invite/callback",
        );
        expect(
            resolvePublicOrigin("http://localhost:5173/invite", {
                PUBLIC_BASE_URL: "https://voicett.liria.me/",
            }),
        ).toBe("https://voicett.liria.me");
        expect(
            resolveTrustedOrigins("https://voicett.liria.me", {
                PUBLIC_BASE_URL: "https://alt.example.com",
            }),
        ).toEqual(["https://voicett.liria.me", "https://alt.example.com"]);
    });

    test("builds Discord Bot invite URL with code grant and minimal permissions", () => {
        const url = new URL(
            buildDiscordInviteUrl({
                clientId: "12345",
                redirectUri: "https://voicett.liria.me/invite/callback",
                state: "abc.123.sig",
            }),
        );
        expect(url.origin + url.pathname).toBe("https://discord.com/oauth2/authorize");
        expect(url.searchParams.get("client_id")).toBe("12345");
        expect(url.searchParams.get("response_type")).toBe("code");
        expect(url.searchParams.get("scope")).toBe("bot applications.commands");
        expect(url.searchParams.get("redirect_uri")).toBe(
            "https://voicett.liria.me/invite/callback",
        );
    });

    test("parses cookie value and exchanges Discord invite code for guild metadata", async () => {
        const cookieHeader = `other=1; ${INVITE_STATE_COOKIE_NAME}=abc.123.sig; path=/`;
        expect(parseCookieValue(cookieHeader, INVITE_STATE_COOKIE_NAME)).toBe("abc.123.sig");

        let capturedUserAgent: string | null = null;
        const mockFetch: FetchLike = async (_url, init) => {
            capturedUserAgent = new Headers(init?.headers).get("User-Agent");
            return new Response(
                JSON.stringify({
                    guild: { id: "987654321098765432", name: "Voice Lounge", icon: "a_hash" },
                }),
                { status: 200 },
            );
        };
        const guild = await exchangeDiscordInviteCode(
            env,
            "oauth-code",
            "https://voicett.liria.me/invite/callback",
            mockFetch,
        );
        expect(capturedUserAgent).toContain("voicett-web/");
        expect(guild?.id).toBe("987654321098765432");
        expect(guild?.name).toBe("Voice Lounge");
        expect(guild?.iconUrl).toContain("/icons/987654321098765432/a_hash.png");
    });

    test("cancels response body on non-2xx error and handles malformed JSON gracefully", async () => {
        let bodyCancelled = false;
        const stream = new ReadableStream({
            cancel() {
                bodyCancelled = true;
            },
        });
        const non2xxRes = await exchangeDiscordInviteCode(
            env,
            "bad-code",
            "https://voicett.liria.me/invite/callback",
            async () => new Response(stream, { status: 400 }),
        );
        expect(non2xxRes).toBeNull();
        expect(bodyCancelled).toBe(true);

        const badJsonRes = await exchangeDiscordInviteCode(
            env,
            "weird-code",
            "https://voicett.liria.me/invite/callback",
            async () => new Response("<html>not json</html>", { status: 200 }),
        );
        expect(badJsonRes).toBeNull();
    });
});
