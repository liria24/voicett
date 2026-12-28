import { beforeEach, describe, expect, test } from "vitest";

import {
    extractBearerToken,
    resetInternalJwtCachesForTest,
    resolveGitHubActionsOidcConfig,
    verifyBotSyncEs256Jwt,
    verifyGitHubActionsOidcJwt,
} from "../server/utils/internal-jwt";

function base64UrlEncode(data: Uint8Array): string {
    let binary = "";
    for (const byte of data) {
        binary += String.fromCharCode(byte);
    }
    return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replaceAll(/=+$/g, "");
}

function encodeJsonB64(obj: Record<string, unknown>): string {
    return base64UrlEncode(new TextEncoder().encode(JSON.stringify(obj)));
}

function spkiDerToPem(der: ArrayBuffer): string {
    const bytes = new Uint8Array(der);
    let binary = "";
    for (const b of bytes) {
        binary += String.fromCharCode(b);
    }
    const b64 = btoa(binary);
    const lines = b64.match(/.{1,64}/g) ?? [];
    return `-----BEGIN PUBLIC KEY-----\n${lines.join("\n")}\n-----END PUBLIC KEY-----`;
}

describe("Internal OIDC & Bot ES256 JWT verification", () => {
    beforeEach(() => {
        resetInternalJwtCachesForTest();
    });

    test("extractBearerToken handles standard and malformed Authorization headers", () => {
        expect(extractBearerToken(new Headers({ authorization: "Bearer abc.def.ghi" }))).toBe(
            "abc.def.ghi",
        );
        expect(extractBearerToken(new Headers({ authorization: "Basic xyz" }))).toBeNull();
        expect(extractBearerToken(new Headers())).toBeNull();
    });

    test("resolveGitHubActionsOidcConfig pins default workflow ref to @refs/heads/main", () => {
        expect(resolveGitHubActionsOidcConfig({})).toBeNull();
        expect(
            resolveGitHubActionsOidcConfig({ PUBLIC_BASE_URL: "https://voicett.liria.me/" }),
        ).toEqual({
            expectedAudience: "https://voicett.liria.me/api/internal/changelog",
            allowedRepo: "liria24/voicett",
            expectedWorkflowRefPrefix:
                "liria24/voicett/.github/workflows/changelog-draft.yml@refs/heads/main",
        });
        expect(
            resolveGitHubActionsOidcConfig({
                GITHUB_ACTIONS_OIDC_AUDIENCE: "https://custom.example/aud",
                GITHUB_ACTIONS_ALLOWED_REPO: "org/repo",
                GITHUB_ACTIONS_WORKFLOW_REF: "org/repo/.github/workflows/custom.yml@",
            }),
        ).toEqual({
            expectedAudience: "https://custom.example/aud",
            allowedRepo: "org/repo",
            expectedWorkflowRefPrefix: "org/repo/.github/workflows/custom.yml@",
        });
    });

    test("verifies valid GitHub Actions RS256 OIDC JWT and rejects mismatched repo/workflow/branch/aud", async () => {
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
        const publicJwk = await crypto.subtle.exportKey("jwk", keyPair.publicKey);
        const nowMs = Date.UTC(2026, 11, 28, 8, 0, 0);
        const nowSec = Math.floor(nowMs / 1000);

        async function signGhaToken(overrides: Record<string, unknown> = {}): Promise<string> {
            const header = encodeJsonB64({ alg: "RS256", typ: "JWT", kid: "gha-key-1" });
            const payload = encodeJsonB64({
                iss: "https://token.actions.githubusercontent.com",
                aud: "https://voicett.liria.me/api/internal/changelog",
                repository: "liria24/voicett",
                job_workflow_ref:
                    "liria24/voicett/.github/workflows/changelog-draft.yml@refs/heads/main",
                actor: "liry24",
                run_id: "123456",
                sha: "abcdef1234567890",
                iat: nowSec - 5,
                exp: nowSec + 300,
                ...overrides,
            });
            const sig = await crypto.subtle.sign(
                "RSASSA-PKCS1-v1_5",
                keyPair.privateKey,
                new TextEncoder().encode(`${header}.${payload}`),
            );
            return `${header}.${payload}.${base64UrlEncode(new Uint8Array(sig))}`;
        }

        const jwksFetch = async (): Promise<Response> =>
            new Response(
                JSON.stringify({
                    keys: [{ ...publicJwk, kid: "gha-key-1", alg: "RS256", use: "sig" }],
                }),
                { status: 200 },
            );

        const config = resolveGitHubActionsOidcConfig({
            PUBLIC_BASE_URL: "https://voicett.liria.me",
        });
        expect(config).not.toBeNull();
        if (!config) {
            return;
        }

        const okRes = await verifyGitHubActionsOidcJwt(await signGhaToken(), config, {
            nowMs,
            fetchImpl: jwksFetch,
        });
        expect(okRes).toEqual({
            ok: true,
            repository: "liria24/voicett",
            actor: "liry24",
            runId: "123456",
            jobWorkflowRef: "liria24/voicett/.github/workflows/changelog-draft.yml@refs/heads/main",
            sha: "abcdef1234567890",
        });

        const badRepo = await verifyGitHubActionsOidcJwt(
            await signGhaToken({ repository: "evil/voicett" }),
            config,
            { nowMs, fetchImpl: jwksFetch },
        );
        expect(badRepo).toEqual({ ok: false, reason: "repository_mismatch" });

        const badWorkflow = await verifyGitHubActionsOidcJwt(
            await signGhaToken({
                job_workflow_ref: "liria24/voicett/.github/workflows/ci.yml@refs/heads/main",
            }),
            config,
            { nowMs, fetchImpl: jwksFetch },
        );
        expect(badWorkflow).toEqual({ ok: false, reason: "workflow_ref_mismatch" });

        const featureBranchWorkflow = await verifyGitHubActionsOidcJwt(
            await signGhaToken({
                job_workflow_ref:
                    "liria24/voicett/.github/workflows/changelog-draft.yml@refs/heads/feat/evil",
            }),
            config,
            { nowMs, fetchImpl: jwksFetch },
        );
        expect(featureBranchWorkflow).toEqual({ ok: false, reason: "workflow_ref_mismatch" });

        const badNbf = await verifyGitHubActionsOidcJwt(
            await signGhaToken({ nbf: "not-a-number" }),
            config,
            { nowMs, fetchImpl: jwksFetch },
        );
        expect(badNbf).toEqual({ ok: false, reason: "invalid_nbf" });

        const expired = await verifyGitHubActionsOidcJwt(
            await signGhaToken({ exp: nowSec - 120 }),
            config,
            { nowMs, fetchImpl: jwksFetch },
        );
        expect(expired).toEqual({ ok: false, reason: "token_expired" });
    });

    test("verifies short-lived Bot ES256 JWT and rejects replay, long TTL, or tampered payload", async () => {
        const keyPair = await crypto.subtle.generateKey(
            { name: "ECDSA", namedCurve: "P-256" },
            true,
            ["sign", "verify"],
        );
        const publicPem = spkiDerToPem(await crypto.subtle.exportKey("spki", keyPair.publicKey));
        const nowMs = Date.UTC(2026, 11, 28, 8, 0, 0);
        const nowSec = Math.floor(nowMs / 1000);

        async function signBotToken(overrides: Record<string, unknown> = {}): Promise<string> {
            const header = encodeJsonB64({ alg: "ES256", typ: "JWT" });
            const payload = encodeJsonB64({
                iss: "voicett-bot",
                aud: "voicett-web-sync",
                sub: "changelog-post-publish",
                iat: nowSec,
                exp: nowSec + 60,
                jti: "0123456789abcdef0123456789abcdef",
                ...overrides,
            });
            const sig = await crypto.subtle.sign(
                { name: "ECDSA", hash: "SHA-256" },
                keyPair.privateKey,
                new TextEncoder().encode(`${header}.${payload}`),
            );
            return `${header}.${payload}.${base64UrlEncode(new Uint8Array(sig))}`;
        }

        const validToken = await signBotToken();
        const first = await verifyBotSyncEs256Jwt(validToken, publicPem, { nowMs });
        expect(first).toEqual({
            ok: true,
            sub: "changelog-post-publish",
            jti: "0123456789abcdef0123456789abcdef",
        });

        // Replaying the exact same jti within the isolate must be rejected.
        const replay = await verifyBotSyncEs256Jwt(validToken, publicPem, { nowMs });
        expect(replay).toEqual({ ok: false, reason: "replayed_jti" });

        // Reject excessively long TTL (> 120s).
        const longTtl = await verifyBotSyncEs256Jwt(
            await signBotToken({ jti: "abcdef0123456789abcdef0123456789", exp: nowSec + 600 }),
            publicPem,
            { nowMs },
        );
        expect(longTtl).toEqual({ ok: false, reason: "token_ttl_too_long" });

        // Reject tampered signature.
        const tampered = `${validToken.slice(0, -2)}AA`;
        const tamperedRes = await verifyBotSyncEs256Jwt(tampered, publicPem, { nowMs });
        expect(tamperedRes.ok).toBe(false);
    });
});
