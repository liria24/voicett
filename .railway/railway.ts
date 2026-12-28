import { defineRailway, github, preserve, project, service, volume } from "railway/iac";

export default defineRailway(() => {
    const voicettData = volume("voicett-data", {
        sizeMB: 1024,
        region: "asia-southeast1-eqsg3a",
    });

    const voicett = service("voicett", {
        source: github("liria24/voicett", {
            branch: "main",
        }),
        build: {
            builder: "DOCKERFILE",
            dockerfilePath: "Dockerfile",
            watchPatterns: [
                "cmd/**",
                "csrc/**",
                "internal/**",
                "Dockerfile",
                ".dockerignore",
                "go.mod",
                "go.sum",
                "THIRD_PARTY_NOTICES.md",
            ],
        },
        deploy: {
            healthcheckPath: "/health",
            drainingSeconds: 60,
            overlapSeconds: 0,
            sleepApplication: false,
            restartPolicyType: "ON_FAILURE",
            restartPolicyMaxRetries: 5,
            multiRegionConfig: {
                "asia-southeast1-eqsg3a": {
                    numReplicas: 1,
                },
            },
        },
        volumeMounts: {
            "/data": voicettData,
        },
        variables: {
            RAILWAY_RUN_UID: "0",
            RAILWAY_DEPLOYMENT_DRAINING_SECONDS: "60",
            DATA_DIR: "/data",
            GOMEMLIMIT: "64MiB",
            MALLOC_ARENA_MAX: "2",
            VOICEVOX_VVM_TIER: "commercial",
            OIDC_AUDIENCE: "https://voicett-api.internal",
            OIDC_ISSUER: preserve(),
            OIDC_ALLOWED_SUBJECTS: preserve(),
            OIDC_JWKS_URL: preserve(),
            OIDC_ALLOW_STATIC_BEARER: preserve(),
            DISCORD_TOKEN: preserve(),
            OWNER_GUILD_ID: preserve(),
            OWNER_USER_IDS: preserve(),
            TELEMETRY_BEARER_TOKEN: preserve(),
            LOG_LEVEL: preserve(),
            VOICEVOX_THREADS: preserve(),
            VOICEVOX_MAX_CONCURRENCY: preserve(),
            VOICEVOX_MAX_RSS_MB: preserve(),
            SINGLE_ENGINE_MODE: preserve(),
            PREWARM_ON_JOIN: preserve(),
            PREWARM_ON_TYPING: preserve(),
            PUBLIC_BASE_URL: preserve(),
            WEB_SYNC_SIGNING_PRIVATE_KEY: preserve(),
        },
    });

    return project("voicett", {
        resources: [
            voicettData,
            voicett,
        ],
    });
});
