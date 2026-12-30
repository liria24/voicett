import { defineEnv, env } from "vite-hub/env";

/**
 * Typed, single-source-of-truth declaration for all string server environment variables.
 * Uses `prefix: false` so existing Cloudflare Worker secrets and variables keep their exact
 * names without a `VITEHUB_` prefix, and keeps all optional integrations `optional: true`
 * so misconfigured or absent third-party tabs degrade gracefully instead of failing startup.
 */
export const appEnv = defineEnv({
    prefix: false,
    server: {
        nodeEnv: env({
            optional: true,
            source: env.source("NODE_ENV"),
        }),
        voicettEnv: env({
            optional: true,
            source: env.source("VOICETT_ENV"),
        }),
        publicBaseUrl: env({
            optional: true,
            source: env.source("PUBLIC_BASE_URL"),
        }),
        ownerUserIds: env({
            optional: true,
            source: env.source("OWNER_USER_IDS"),
        }),
        preview: {
            accessTeamDomain: env({
                optional: true,
                source: env.source("CF_ACCESS_TEAM_DOMAIN"),
            }),
            accessAud: env({
                optional: true,
                source: env.source("CF_ACCESS_PREVIEW_AUD"),
            }),
            allowedEmails: env({
                optional: true,
                secret: true,
                source: env.source("CF_ACCESS_PREVIEW_ALLOWED_EMAILS"),
            }),
        },
        voicett: {
            apiBaseUrl: env({
                optional: true,
                source: env.source("VOICETT_API_BASE_URL"),
            }),
            obsWsUrl: env({
                optional: true,
                source: env.source("VOICETT_OBS_WS_URL"),
            }),
            oidcAudience: env({
                optional: true,
                source: env.source("OIDC_AUDIENCE"),
            }),
            devLocalBearerToken: env({
                optional: true,
                secret: true,
                source: env.source("DEV_LOCAL_BEARER_TOKEN"),
            }),
        },
        discord: {
            clientId: env({
                optional: true,
                source: env.source(["AUTH_DISCORD_CLIENT_ID", "DISCORD_CLIENT_ID"]),
            }),
            clientSecret: env({
                optional: true,
                secret: true,
                source: env.source(["AUTH_DISCORD_CLIENT_SECRET", "DISCORD_CLIENT_SECRET"]),
            }),
        },
        twitch: {
            clientId: env({
                optional: true,
                source: env.source(["AUTH_TWITCH_CLIENT_ID", "TWITCH_CLIENT_ID"]),
            }),
            clientSecret: env({
                optional: true,
                secret: true,
                source: env.source(["AUTH_TWITCH_CLIENT_SECRET", "TWITCH_CLIENT_SECRET"]),
            }),
        },
        google: {
            clientId: env({
                optional: true,
                source: env.source(["AUTH_GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_ID"]),
            }),
            clientSecret: env({
                optional: true,
                secret: true,
                source: env.source(["AUTH_GOOGLE_CLIENT_SECRET", "GOOGLE_CLIENT_SECRET"]),
            }),
        },
        studio: {
            oidcAudience: env({
                optional: true,
                source: env.source("STUDIO_OIDC_AUDIENCE"),
            }),
            delegationPrivateKey: env({
                optional: true,
                secret: true,
                source: env.source("STUDIO_DELEGATION_PRIVATE_KEY"),
            }),
            delegationKeyId: env({
                optional: true,
                source: env.source("STUDIO_DELEGATION_KEY_ID"),
            }),
            tokenSealSecret: env({
                optional: true,
                secret: true,
                source: env.source("STREAM_TOKEN_SEAL_SECRET"),
            }),
            tokenSealSecretPrevious: env({
                optional: true,
                secret: true,
                source: env.source("STREAM_TOKEN_SEAL_SECRET_PREVIOUS"),
            }),
        },
        auth: {
            vitehubSecret: env({
                optional: true,
                secret: true,
                source: env.source("VITEHUB_SECRET"),
            }),
            vitehubSecretPrevious: env({
                optional: true,
                secret: true,
                source: env.source("VITEHUB_SECRET_PREVIOUS"),
            }),
        },
        railway: {
            apiToken: env({
                optional: true,
                secret: true,
                source: env.source("RAILWAY_API_TOKEN"),
            }),
            projectId: env({
                optional: true,
                source: env.source("RAILWAY_PROJECT_ID"),
            }),
            environmentId: env({
                optional: true,
                source: env.source("RAILWAY_ENVIRONMENT_ID"),
            }),
            serviceId: env({
                optional: true,
                source: env.source("RAILWAY_SERVICE_ID"),
            }),
            volumeId: env({
                optional: true,
                source: env.source("RAILWAY_VOLUME_ID"),
            }),
        },
        cloudflare: {
            apiToken: env({
                optional: true,
                secret: true,
                source: env.source("CLOUDFLARE_API_TOKEN"),
            }),
            accountId: env({
                optional: true,
                source: env.source("CLOUDFLARE_ACCOUNT_ID"),
            }),
            workersScriptName: env({
                optional: true,
                source: env.source("CLOUDFLARE_WORKERS_SCRIPT_NAME"),
            }),
            d1DatabaseId: env({
                optional: true,
                source: env.source("CLOUDFLARE_D1_DATABASE_ID"),
            }),
            workersPlan: env({
                optional: true,
                source: env.source("CLOUDFLARE_WORKERS_PLAN"),
            }),
        },
        github: {
            appId: env({
                optional: true,
                source: env.source(["VITEHUB_GITHUB_APP_ID", "FORGES_GITHUB_APP_ID"]),
            }),
            privateKey: env({
                optional: true,
                secret: true,
                source: env.source(["VITEHUB_GITHUB_PRIVATE_KEY", "FORGES_GITHUB_PRIVATE_KEY"]),
            }),
            installationId: env({
                optional: true,
                source: env.source([
                    "VITEHUB_GITHUB_INSTALLATION_ID",
                    "FORGES_GITHUB_INSTALLATION_ID",
                ]),
            }),
            repo: env({
                optional: true,
                source: env.source("FORGES_GITHUB_REPO"),
            }),
            repos: env({
                optional: true,
                source: env.source("FORGES_GITHUB_REPOS"),
            }),
            readOnly: env({
                optional: true,
                source: env.source("FORGES_GITHUB_READ_ONLY"),
            }),
        },
        githubActionsOidc: {
            audience: env({
                optional: true,
                source: env.source("GITHUB_ACTIONS_OIDC_AUDIENCE"),
            }),
            allowedRepo: env({
                optional: true,
                source: env.source("GITHUB_ACTIONS_ALLOWED_REPO"),
            }),
            workflowRef: env({
                optional: true,
                source: env.source("GITHUB_ACTIONS_WORKFLOW_REF"),
            }),
        },
        botSync: {
            publicKey: env({
                optional: true,
                source: env.source("BOT_SYNC_PUBLIC_KEY"),
            }),
        },
        security: {
            configSealSecret: env({
                optional: true,
                secret: true,
                source: env.source("SECURITY_CONFIG_SEAL_SECRET"),
            }),
            configSealSecretPrevious: env({
                optional: true,
                secret: true,
                source: env.source("SECURITY_CONFIG_SEAL_SECRET_PREVIOUS"),
            }),
            webhookUrl: env({
                optional: true,
                secret: true,
                source: env.source("SECURITY_WEBHOOK_URL"),
            }),
            alertMinSeverity: env({
                optional: true,
                source: env.source("SECURITY_ALERT_MIN_SEVERITY"),
            }),
            railwayMonthlyUsdThreshold: env({
                optional: true,
                source: env.source("SECURITY_RAILWAY_MONTHLY_USD_THRESHOLD"),
            }),
            railwayMemoryPressureMib: env({
                optional: true,
                source: env.source("SECURITY_RAILWAY_MEMORY_PRESSURE_MIB"),
            }),
            allowedCountries: env({
                optional: true,
                source: env.source("SECURITY_ALLOWED_COUNTRIES"),
            }),
        },
    },
});

export type AppServerEnv = ReturnType<typeof appEnv.useServerEnv>;
