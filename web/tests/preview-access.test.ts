import { beforeEach, describe, expect, test } from "vitest";

import {
    extractCloudflareAccessJwt,
    isPreviewEnvironment,
    isPreviewHost,
    isPreviewRequest,
    resetPreviewJwksCacheForTest,
    resolvePreviewAccessConfig,
    verifyCloudflareAccessJwt,
} from "../server/utils/preview-access";

function toBase64Url(bytes: Uint8Array): string {
    let binary = "";
    for (const byte of bytes) {
        binary += String.fromCharCode(byte);
    }
    return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

function encodeJsonPart(obj: Record<string, unknown>): string {
    return toBase64Url(new TextEncoder().encode(JSON.stringify(obj)));
}

async function createRsaTestPair(kid: string) {
    const keyPair = await crypto.subtle.generateKey(
        {
            name: "RSASSA-PKCS1-v1_5",
            modulusLength: 2048,
            publicExponent: new Uint8Array([1, 0, 1]),
            hash: "SHA-256",
        },
        true,
        ["sign", "verify"],
    );
    const publicJwk = (await crypto.subtle.exportKey("jwk", keyPair.publicKey)) as JsonWebKey & {
        kid?: string;
    };
    publicJwk.kid = kid;
    return { privateKey: keyPair.privateKey, publicJwk };
}

async function signRs256Jwt(
    privateKey: CryptoKey,
    header: Record<string, unknown>,
    payload: Record<string, unknown>,
): Promise<string> {
    const signingInput = `${encodeJsonPart(header)}.${encodeJsonPart(payload)}`;
    const sigBuf = await crypto.subtle.sign(
        "RSASSA-PKCS1-v1_5",
        privateKey,
        new TextEncoder().encode(signingInput),
    );
    return `${signingInput}.${toBase64Url(new Uint8Array(sigBuf))}`;
}

describe("preview-access Cloudflare Access RS256 verifier", () => {
    const TEAM_DOMAIN = "example.cloudflareaccess.com";
    const EXPECTED_AUD = "aud-preview-123";
    const OWNER_EMAIL = "owner@example.com";

    beforeEach(() => {
        resetPreviewJwksCacheForTest();
    });

    test("detects preview environment and *.workers.dev hosts cleanly", () => {
        expect(isPreviewEnvironment({ VOICETT_ENV: "preview" })).toBe(true);
        expect(isPreviewEnvironment({ VOICETT_ENV: "production" })).toBe(false);
        expect(isPreviewHost("https://pr-55-voicett-web.liry.workers.dev/admin")).toBe(true);
        expect(isPreviewHost("https://voicett.liria.me/uptime")).toBe(false);
        expect(isPreviewRequest({}, "https://pr-55-voicett-web.liry.workers.dev/uptime")).toBe(
            true,
        );
        expect(isPreviewRequest({}, "https://voicett.liria.me/uptime")).toBe(false);
    });

    test("extracts JWT from Cf-Access-Jwt-Assertion header or CF_Authorization cookie", () => {
        const fromHeader = new Headers({ "cf-access-jwt-assertion": "hdr.jwt.token" });
        expect(extractCloudflareAccessJwt(fromHeader)).toBe("hdr.jwt.token");

        const fromCookie = new Headers({ cookie: "other=1; CF_Authorization=ck.jwt.token; x=2" });
        expect(extractCloudflareAccessJwt(fromCookie)).toBe("ck.jwt.token");

        expect(extractCloudflareAccessJwt(new Headers())).toBeNull();
    });

    test("fails closed in resolvePreviewAccessConfig when any required field is missing", () => {
        expect(
            resolvePreviewAccessConfig({
                CF_ACCESS_TEAM_DOMAIN: TEAM_DOMAIN,
                CF_ACCESS_PREVIEW_AUD: EXPECTED_AUD,
            }),
        ).toBeNull();

        expect(
            resolvePreviewAccessConfig({
                CF_ACCESS_TEAM_DOMAIN: TEAM_DOMAIN,
                CF_ACCESS_PREVIEW_AUD: EXPECTED_AUD,
                CF_ACCESS_PREVIEW_ALLOWED_EMAILS: OWNER_EMAIL,
            }),
        ).toEqual({
            teamDomain: TEAM_DOMAIN,
            expectedAud: EXPECTED_AUD,
            allowedEmails: [OWNER_EMAIL],
        });
    });

    test("verifies a valid RS256 Cloudflare Access JWT and rejects tampered/expired/unauthorized tokens", async () => {
        const { privateKey, publicJwk } = await createRsaTestPair("kid-1");
        const nowMs = Date.UTC(2026, 11, 25, 12, 0, 0);
        const nowSec = Math.floor(nowMs / 1000);
        let jwksFetchCount = 0;

        const mockFetch = async () => {
            jwksFetchCount += 1;
            return new Response(JSON.stringify({ keys: [publicJwk] }), {
                status: 200,
                headers: { "Content-Type": "application/json" },
            });
        };

        const validToken = await signRs256Jwt(
            privateKey,
            { alg: "RS256", kid: "kid-1", typ: "JWT" },
            {
                iss: `https://${TEAM_DOMAIN}`,
                aud: [EXPECTED_AUD],
                exp: nowSec + 600,
                nbf: nowSec - 10,
                sub: "user-123",
                email: "Owner@Example.com",
            },
        );

        const okRes = await verifyCloudflareAccessJwt(validToken, {
            teamDomain: TEAM_DOMAIN,
            expectedAud: EXPECTED_AUD,
            allowedEmails: [OWNER_EMAIL],
            nowMs,
            fetchImpl: mockFetch,
        });
        expect(okRes).toEqual({ ok: true, email: OWNER_EMAIL, sub: "user-123" });
        expect(jwksFetchCount).toBe(1);

        // Second verification uses isolate JWKS cache without re-fetching
        const cachedRes = await verifyCloudflareAccessJwt(validToken, {
            teamDomain: TEAM_DOMAIN,
            expectedAud: EXPECTED_AUD,
            allowedEmails: [OWNER_EMAIL],
            nowMs: nowMs + 1000,
            fetchImpl: mockFetch,
        });
        expect(cachedRes.ok).toBe(true);
        expect(jwksFetchCount).toBe(1);

        // Tampered payload fails cryptographic signature check
        const [h, , s] = validToken.split(".");
        const tamperedPayload = encodeJsonPart({
            iss: `https://${TEAM_DOMAIN}`,
            aud: [EXPECTED_AUD],
            exp: nowSec + 9999,
            sub: "attacker",
            email: OWNER_EMAIL,
        });
        const tamperedRes = await verifyCloudflareAccessJwt(`${h}.${tamperedPayload}.${s}`, {
            teamDomain: TEAM_DOMAIN,
            expectedAud: EXPECTED_AUD,
            allowedEmails: [OWNER_EMAIL],
            nowMs,
            fetchImpl: mockFetch,
        });
        expect(tamperedRes).toEqual({ ok: false, reason: "invalid_signature" });

        // Wrong audience is rejected
        const wrongAudToken = await signRs256Jwt(
            privateKey,
            { alg: "RS256", kid: "kid-1" },
            {
                iss: `https://${TEAM_DOMAIN}`,
                aud: ["some-other-app-aud"],
                exp: nowSec + 600,
                email: OWNER_EMAIL,
            },
        );
        expect(
            await verifyCloudflareAccessJwt(wrongAudToken, {
                teamDomain: TEAM_DOMAIN,
                expectedAud: EXPECTED_AUD,
                allowedEmails: [OWNER_EMAIL],
                nowMs,
                fetchImpl: mockFetch,
            }),
        ).toEqual({ ok: false, reason: "audience_mismatch" });

        // Non-owner email is rejected even with valid signature and aud
        const otherEmailToken = await signRs256Jwt(
            privateKey,
            { alg: "RS256", kid: "kid-1" },
            {
                iss: `https://${TEAM_DOMAIN}`,
                aud: [EXPECTED_AUD],
                exp: nowSec + 600,
                email: "stranger@example.com",
            },
        );
        expect(
            await verifyCloudflareAccessJwt(otherEmailToken, {
                teamDomain: TEAM_DOMAIN,
                expectedAud: EXPECTED_AUD,
                allowedEmails: [OWNER_EMAIL],
                nowMs,
                fetchImpl: mockFetch,
            }),
        ).toEqual({ ok: false, reason: "email_not_allowed" });

        // Expired token is rejected
        const expiredToken = await signRs256Jwt(
            privateKey,
            { alg: "RS256", kid: "kid-1" },
            {
                iss: `https://${TEAM_DOMAIN}`,
                aud: [EXPECTED_AUD],
                exp: nowSec - 120,
                email: OWNER_EMAIL,
            },
        );
        expect(
            await verifyCloudflareAccessJwt(expiredToken, {
                teamDomain: TEAM_DOMAIN,
                expectedAud: EXPECTED_AUD,
                allowedEmails: [OWNER_EMAIL],
                nowMs,
                fetchImpl: mockFetch,
            }),
        ).toEqual({ ok: false, reason: "token_expired" });

        // alg: none is rejected immediately
        const noneToken = `${encodeJsonPart({ alg: "none", kid: "kid-1" })}.${encodeJsonPart({
            iss: `https://${TEAM_DOMAIN}`,
            aud: [EXPECTED_AUD],
            exp: nowSec + 600,
            email: OWNER_EMAIL,
        })}.fake`;
        expect(
            await verifyCloudflareAccessJwt(noneToken, {
                teamDomain: TEAM_DOMAIN,
                expectedAud: EXPECTED_AUD,
                allowedEmails: [OWNER_EMAIL],
                nowMs,
                fetchImpl: mockFetch,
            }),
        ).toEqual({ ok: false, reason: "unsupported_alg_or_kid" });
    });
});
