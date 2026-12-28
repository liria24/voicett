import { SecretEnv } from "vite-hub/env";
import { runWithCloudflareEnv } from "vite-hub/env/server";
import { describe, expect, test } from "vitest";

import { appEnv } from "../server/env";
import { resolveEdgeCacheOrigin } from "../server/utils/edge-cache";
import { readEnvString } from "../server/utils/env";
import { getRuntimeEnv } from "../server/utils/runtime-env";

describe("ViteHub native Server Env (appEnv) and public URL resolution", () => {
    test("reads typed server env with SecretEnv redaction on all 7 sensitive keys", () => {
        const scopedEnv = {
            NODE_ENV: "production",
            PUBLIC_BASE_URL: "https://voicett.liria.me",
            OWNER_USER_IDS: "111,222",
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            OIDC_AUDIENCE: "https://voicett-api.internal",
            DEV_LOCAL_BEARER_TOKEN: "dev-bearer-secret",
            AUTH_DISCORD_CLIENT_ID: "discord-id",
            AUTH_DISCORD_CLIENT_SECRET: "discord-secret-val",
            VITEHUB_SECRET: "vitehub-secret-0123456789abcdef0123456789",
            RAILWAY_API_TOKEN: "railway-token-val",
            CLOUDFLARE_API_TOKEN: "cf-token-val",
            FORGES_GITHUB_APP_ID: "123456",
            FORGES_GITHUB_PRIVATE_KEY:
                "-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----",
            FORGES_GITHUB_INSTALLATION_ID: "987654",
            SECURITY_WEBHOOK_URL: "https://discord.com/api/webhooks/1/secret",
            GITHUB_ACTIONS_OIDC_AUDIENCE: "https://voicett.liria.me/api/internal/changelog",
            GITHUB_ACTIONS_ALLOWED_REPO: "liria24/voicett",
            GITHUB_ACTIONS_WORKFLOW_REF:
                "liria24/voicett/.github/workflows/changelog-draft.yml@refs/heads/main",
            BOT_SYNC_PUBLIC_KEY:
                "-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE\n-----END PUBLIC KEY-----",
        };

        runWithCloudflareEnv(scopedEnv, () => {
            const parsed = appEnv.useServerEnv();
            expect(parsed.nodeEnv).toBe("production");
            expect(parsed.publicBaseUrl).toBe("https://voicett.liria.me");
            expect(parsed.voicett.apiBaseUrl).toBe("https://api.voicett.liria.me");
            expect(parsed.discord.clientId).toBe("discord-id");
            expect(parsed.github.appId).toBe("123456");

            const secrets = [
                { secret: parsed.voicett.devLocalBearerToken, expected: "dev-bearer-secret" },
                { secret: parsed.discord.clientSecret, expected: "discord-secret-val" },
                {
                    secret: parsed.auth.vitehubSecret,
                    expected: "vitehub-secret-0123456789abcdef0123456789",
                },
                { secret: parsed.railway.apiToken, expected: "railway-token-val" },
                { secret: parsed.cloudflare.apiToken, expected: "cf-token-val" },
                {
                    secret: parsed.github.privateKey,
                    expected: "-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----",
                },
                {
                    secret: parsed.security.webhookUrl,
                    expected: "https://discord.com/api/webhooks/1/secret",
                },
            ];

            for (const { secret, expected } of secrets) {
                expect(secret).toBeInstanceOf(SecretEnv);
                expect(String(secret)).toBe("<redacted>");
                expect(JSON.stringify(secret)).toBe('"<redacted>"');
                expect(secret?.unseal()).toBe(expected);
            }

            const projected = getRuntimeEnv();
            expect(projected.DB).toBeUndefined();
            // Secrets remain wrapped in SecretEnv on EnvRecord and unseal lazily via readEnvString().
            expect(projected.RAILWAY_API_TOKEN).toBeInstanceOf(SecretEnv);
            expect(String(projected.RAILWAY_API_TOKEN)).toBe("<redacted>");
            expect(projected.CLOUDFLARE_API_TOKEN).toBeInstanceOf(SecretEnv);
            expect(projected.FORGES_GITHUB_PRIVATE_KEY).toBeInstanceOf(SecretEnv);
            expect(projected.SECURITY_WEBHOOK_URL).toBeInstanceOf(SecretEnv);
            expect(readEnvString(projected, "RAILWAY_API_TOKEN")).toBe("railway-token-val");
            expect(readEnvString(projected, "CLOUDFLARE_API_TOKEN")).toBe("cf-token-val");
            expect(readEnvString(projected, "FORGES_GITHUB_APP_ID")).toBe("123456");
            expect(readEnvString(projected, "SECURITY_WEBHOOK_URL")).toBe(
                "https://discord.com/api/webhooks/1/secret",
            );
            expect(readEnvString(projected, "GITHUB_ACTIONS_OIDC_AUDIENCE")).toBe(
                "https://voicett.liria.me/api/internal/changelog",
            );
            expect(readEnvString(projected, "GITHUB_ACTIONS_ALLOWED_REPO")).toBe("liria24/voicett");
            expect(readEnvString(projected, "GITHUB_ACTIONS_WORKFLOW_REF")).toBe(
                "liria24/voicett/.github/workflows/changelog-draft.yml@refs/heads/main",
            );
            expect(readEnvString(projected, "BOT_SYNC_PUBLIC_KEY")).toBe(
                "-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE\n-----END PUBLIC KEY-----",
            );
        });
    });

    test("prefers VITEHUB_GITHUB_* over FORGES_GITHUB_* and AUTH_DISCORD_* over DISCORD_*", () => {
        runWithCloudflareEnv(
            {
                DISCORD_CLIENT_ID: "legacy-discord",
                AUTH_DISCORD_CLIENT_ID: "canonical-discord",
                FORGES_GITHUB_APP_ID: "111",
                VITEHUB_GITHUB_APP_ID: "222",
                FORGES_GITHUB_INSTALLATION_ID: "333",
                VITEHUB_GITHUB_INSTALLATION_ID: "444",
            },
            () => {
                const parsed = appEnv.useServerEnv();
                expect(parsed.discord.clientId).toBe("canonical-discord");
                expect(parsed.github.appId).toBe("222");
                expect(parsed.github.installationId).toBe("444");
            },
        );
    });

    test("resolves edge cache origin from VITEHUB_PUBLIC_URL with canonical fallback", () => {
        const defaultOrigin = resolveEdgeCacheOrigin();
        expect(defaultOrigin).toBe("https://voicett.liria.me");

        const overridden = runWithCloudflareEnv(
            { VITEHUB_PUBLIC_URL: "https://custom.example.com/" },
            () => resolveEdgeCacheOrigin(),
        );
        expect(overridden).toBe("https://custom.example.com");

        const invalidFallback = runWithCloudflareEnv({ VITEHUB_PUBLIC_URL: "not-a-url" }, () =>
            resolveEdgeCacheOrigin(),
        );
        expect(invalidFallback).toBe("https://voicett.liria.me");
    });
});
