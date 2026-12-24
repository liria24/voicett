import { describe, expect, test } from "vitest";

import {
    buildBetterAuthSessionSetCookieHeader,
    buildExpiredCookieHeader,
    isDevLocalAuthEnabled,
    isLoopbackHost,
    isLoopbackLocalRequest,
    isSameOriginDevRequest,
    resolveDevLocalOwnerId,
    resolveDevLocalOwnerName,
    signBetterAuthCookieValue,
} from "../server/utils/dev-local-auth";

describe("dev-local-auth", () => {
    describe("isDevLocalAuthEnabled", () => {
        test("requires dev mode, non-production NODE_ENV, and explicit opt-in flag", () => {
            expect(isDevLocalAuthEnabled(false, { VOICETT_DEV_LOCAL_AUTH: "1" })).toBe(false);
            expect(isDevLocalAuthEnabled(true, {})).toBe(false);
            expect(isDevLocalAuthEnabled(true, { VOICETT_DEV_LOCAL_AUTH: "0" })).toBe(false);
            expect(isDevLocalAuthEnabled(true, { VOICETT_DEV_LOCAL_AUTH: "false" })).toBe(false);
            expect(
                isDevLocalAuthEnabled(true, {
                    NODE_ENV: "production",
                    VOICETT_DEV_LOCAL_AUTH: "1",
                }),
            ).toBe(false);
            expect(isDevLocalAuthEnabled(true, { VOICETT_DEV_LOCAL_AUTH: "1" })).toBe(true);
            expect(
                isDevLocalAuthEnabled(true, {
                    NODE_ENV: "development",
                    VOICETT_DEV_LOCAL_AUTH: "true",
                }),
            ).toBe(true);
        });
    });

    describe("isLoopbackHost", () => {
        test("accepts loopback hosts with or without ports and rejects spoofed hosts", () => {
            expect(isLoopbackHost("localhost")).toBe(true);
            expect(isLoopbackHost("localhost:3000")).toBe(true);
            expect(isLoopbackHost("127.0.0.1")).toBe(true);
            expect(isLoopbackHost("127.0.0.1:8787")).toBe(true);
            expect(isLoopbackHost("::1")).toBe(true);
            expect(isLoopbackHost("[::1]")).toBe(true);
            expect(isLoopbackHost("[::1]:3000")).toBe(true);

            expect(isLoopbackHost("localhost.evil.test")).toBe(false);
            expect(isLoopbackHost("127.0.0.1.evil.test")).toBe(false);
            expect(isLoopbackHost("evil.test@localhost")).toBe(false);
            expect(isLoopbackHost("localhost/evil.test")).toBe(false);
            expect(isLoopbackHost("localhost?evil=1")).toBe(false);
            expect(isLoopbackHost("localhost#evil")).toBe(false);
            expect(isLoopbackHost("voicett.liria.me")).toBe(false);
            expect(isLoopbackHost("192.168.1.10:3000")).toBe(false);
            expect(isLoopbackHost("localhost, evil.test")).toBe(false);
            expect(isLoopbackHost("")).toBe(false);
        });
    });

    describe("isLoopbackLocalRequest", () => {
        test("allows clean loopback requests and blocks proxied or non-loopback requests", () => {
            expect(
                isLoopbackLocalRequest({
                    url: "http://localhost:3000/api/dev/session",
                    headers: new Headers({ host: "localhost:3000" }),
                }),
            ).toBe(true);

            expect(
                isLoopbackLocalRequest({
                    url: "http://127.0.0.1:3000/api/dev/session",
                    headers: new Headers({ host: "127.0.0.1:3000" }),
                }),
            ).toBe(true);

            expect(
                isLoopbackLocalRequest({
                    url: "http://localhost:3000/api/dev/session",
                    headers: new Headers({
                        host: "localhost:3000",
                        "cf-ray": "9123456789abcdef-NRT",
                    }),
                }),
            ).toBe(false);

            expect(
                isLoopbackLocalRequest({
                    url: "http://localhost:3000/api/dev/session",
                    headers: new Headers({
                        host: "localhost:3000",
                        "cf-connecting-ip": "203.0.113.10",
                    }),
                }),
            ).toBe(false);

            expect(
                isLoopbackLocalRequest({
                    url: "http://localhost:3000/api/dev/session",
                    headers: new Headers({
                        host: "localhost:3000",
                        "x-forwarded-host": "preview.trycloudflare.com",
                    }),
                }),
            ).toBe(false);

            expect(
                isLoopbackLocalRequest({
                    url: "https://voicett.liria.me/api/dev/session",
                    headers: new Headers({ host: "voicett.liria.me" }),
                }),
            ).toBe(false);
        });
    });

    describe("isSameOriginDevRequest", () => {
        test("blocks cross-site and mismatched origin/referer POSTs", () => {
            expect(
                isSameOriginDevRequest({
                    url: "http://localhost:3000/api/dev/session",
                    headers: new Headers({
                        origin: "http://localhost:3000",
                        "sec-fetch-site": "same-origin",
                    }),
                }),
            ).toBe(true);

            expect(
                isSameOriginDevRequest({
                    url: "http://localhost:3000/api/dev/session",
                    headers: new Headers({
                        origin: "https://evil.example",
                    }),
                }),
            ).toBe(false);

            expect(
                isSameOriginDevRequest({
                    url: "http://localhost:3000/api/dev/session",
                    headers: new Headers({
                        referer: "https://evil.example/attack",
                    }),
                }),
            ).toBe(false);

            expect(
                isSameOriginDevRequest({
                    url: "http://localhost:3000/api/dev/session",
                    headers: new Headers({
                        "sec-fetch-site": "cross-site",
                    }),
                }),
            ).toBe(false);

            expect(
                isSameOriginDevRequest({
                    url: "http://localhost:3000/api/dev/session",
                    headers: new Headers(),
                }),
            ).toBe(true);
        });
    });

    describe("resolveDevLocalOwnerId & name", () => {
        test("prefers explicit valid snowflake over OWNER_USER_IDS and rejects invalid IDs", () => {
            expect(
                resolveDevLocalOwnerId(
                    { OWNER_USER_IDS: "111111111111111111,222222222222222222" },
                    {},
                ),
            ).toBe("111111111111111111");

            expect(
                resolveDevLocalOwnerId(
                    { OWNER_USER_IDS: "111111111111111111" },
                    { VOICETT_DEV_LOCAL_OWNER_ID: "333333333333333333" },
                ),
            ).toBe("333333333333333333");

            expect(
                resolveDevLocalOwnerId(
                    { OWNER_USER_IDS: "111111111111111111" },
                    { VOICETT_DEV_LOCAL_OWNER_ID: "not-a-snowflake" },
                ),
            ).toBeNull();

            expect(resolveDevLocalOwnerId({ OWNER_USER_IDS: "bad,123" }, {})).toBeNull();
            expect(resolveDevLocalOwnerName({})).toBe("Local Dev Owner");
            expect(resolveDevLocalOwnerName({ VOICETT_DEV_LOCAL_OWNER_NAME: "  Alice  " })).toBe(
                "Alice",
            );
        });
    });

    describe("Better Auth cookie signing", () => {
        test("produces a valid HMAC-SHA256 signed Better Auth cookie value and header", async () => {
            const secret = "test-better-auth-secret-value-0123456789";
            const token = "session-token-abc123";
            const signed = await signBetterAuthCookieValue(token, secret);
            const decoded = decodeURIComponent(signed);
            const dotIdx = decoded.lastIndexOf(".");
            expect(dotIdx).toBeGreaterThan(0);
            const payload = decoded.slice(0, dotIdx);
            const sigB64 = decoded.slice(dotIdx + 1);
            expect(payload).toBe(token);

            const key = await crypto.subtle.importKey(
                "raw",
                new TextEncoder().encode(secret),
                { name: "HMAC", hash: "SHA-256" },
                false,
                ["verify"],
            );
            const sigBytes = Uint8Array.from(atob(sigB64), (ch) => ch.charCodeAt(0));
            const verified = await crypto.subtle.verify(
                "HMAC",
                key,
                sigBytes,
                new TextEncoder().encode(token),
            );
            expect(verified).toBe(true);

            const header = await buildBetterAuthSessionSetCookieHeader({
                cookieName: "better-auth.session_token",
                token,
                secret,
                attributes: {
                    httpOnly: true,
                    sameSite: "lax",
                    path: "/",
                    maxAge: 604800,
                },
            });
            expect(header).toBe(
                `better-auth.session_token=${signed}; Max-Age=604800; Path=/; HttpOnly; SameSite=Lax`,
            );

            const expired = buildExpiredCookieHeader("better-auth.session_data", {
                httpOnly: true,
                sameSite: "lax",
                path: "/",
            });
            expect(expired).toBe(
                "better-auth.session_data=; Max-Age=0; Path=/; HttpOnly; SameSite=Lax",
            );
        });
    });
});
