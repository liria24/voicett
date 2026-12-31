import { defineRailway, github, preserve, project, service, volume } from "railway/iac";

const REGION = "asia-southeast1-eqsg3a";

const BACKEND_WATCH_PATTERNS = [
    "cmd/**",
    "csrc/**",
    "internal/**",
    "Dockerfile",
    ".dockerignore",
    "go.mod",
    "go.sum",
    "THIRD_PARTY_NOTICES.md",
];

function buildBotVariables(isStaging: boolean) {
    const base = {
        RAILWAY_RUN_UID: "0",
        RAILWAY_DEPLOYMENT_DRAINING_SECONDS: "60",
        DATA_DIR: "/data",
        GOMEMLIMIT: "128MiB",
        MALLOC_ARENA_MAX: "2",
        VOICEVOX_VVM_TIER: "commercial",
        OIDC_AUDIENCE: "https://voicett-api.internal",
        OIDC_ISSUER: preserve(),
        OIDC_ALLOWED_SUBJECTS: preserve(),
        OIDC_JWKS_URL: preserve(),
        OIDC_ALLOW_STATIC_BEARER: preserve(),
        LIVE_OIDC_AUDIENCE: preserve(),
        LIVE_OIDC_ALLOWED_SUBJECTS: preserve(),
        LIVE_DELEGATION_PUBLIC_KEYS: preserve(),
        LIVE_DELEGATION_KEY_ID: preserve(),
        TWITCH_CLIENT_ID: preserve(),
        YOUTUBE_DAILY_QUOTA_BUDGET: preserve(),
        DISCORD_TOKEN: preserve(),
        OWNER_GUILD_ID: preserve(),
        OWNER_USER_IDS: preserve(),
        TELEMETRY_BEARER_TOKEN: preserve(),
        LOG_LEVEL: preserve(),
        VOICEVOX_THREADS: preserve(),
        VOICEVOX_MAX_CONCURRENCY: preserve(),
        VOICEVOX_MAX_WORKERS: preserve(),
        VOICEVOX_CONCURRENT_SESSIONS: preserve(),
        VOICEVOX_CONCURRENT_PER_WORKER: preserve(),
        VOICEVOX_ORT_OPT_LEVEL: preserve(),
        VOICEVOX_MAX_RSS_MB: preserve(),
        SINGLE_ENGINE_MODE: preserve(),
        PREWARM_ON_JOIN: preserve(),
        PREWARM_ON_TYPING: preserve(),
        PUBLIC_BASE_URL: preserve(),
        WEB_SYNC_SIGNING_PRIVATE_KEY: preserve(),
        PRIVACY_HMAC_KEY: preserve(),
    };
    if (!isStaging) {
        return base;
    }
    return {
        ...base,
        DEV_IDLE_SHUTDOWN: "30m",
        DEV_MAX_UPTIME: "2h",
    };
}

export default defineRailway((ctx) => {
    const envName = (ctx.environment ?? ctx.environmentName ?? "production").trim().toLowerCase() || "production";

    if (envName === "production") {
        const voicettData = volume("voicett-data", {
            sizeMB: 2048,
            region: REGION,
        });

        const voicett = service("voicett", {
            source: github("liria24/voicett", {
                branch: "main",
                checkSuites: true,
            }),
            build: {
                builder: "DOCKERFILE",
                dockerfilePath: "Dockerfile",
                watchPatterns: BACKEND_WATCH_PATTERNS,
            },
            deploy: {
                healthcheckPath: "/health",
                drainingSeconds: 60,
                overlapSeconds: 0,
                sleepApplication: false,
                restartPolicyType: "ON_FAILURE",
                restartPolicyMaxRetries: 5,
                multiRegionConfig: {
                    [REGION]: {
                        numReplicas: 1,
                    },
                },
            },
            volumeMounts: {
                "/data": voicettData,
            },
            variables: buildBotVariables(false),
        });

        return project("voicett", {
            resources: [
                voicettData,
                voicett,
            ],
        });
    }

    if (envName === "staging") {
        const stagingData = volume("voicett-staging-data", {
            sizeMB: 2048,
            region: REGION,
        });
        const benchData = volume("voicett-bench-data", {
            sizeMB: 2048,
            region: REGION,
        });

        // On-demand dev/staging Discord bot (no GitHub auto-deploy). Mirrors production
        // Gateway Session Handoff settings while auto-stopping after idle/max-uptime at $0 idle compute.
        const stagingBot = service("voicett", {
            build: {
                builder: "DOCKERFILE",
                dockerfilePath: "Dockerfile",
                watchPatterns: BACKEND_WATCH_PATTERNS,
            },
            deploy: {
                healthcheckPath: "/health",
                drainingSeconds: 60,
                overlapSeconds: 0,
                sleepApplication: true,
                restartPolicyType: "NEVER",
                multiRegionConfig: {
                    [REGION]: {
                        numReplicas: 1,
                    },
                },
            },
            volumeMounts: {
                "/data": stagingData,
            },
            variables: buildBotVariables(true),
        });

        // Isolated one-shot benchmark runner (no DISCORD_TOKEN, dedicated scratch volume).
        // Exits 0 upon completion and uses Serverless sleep + restartPolicy NEVER as a $0 safety net.
        const benchRunner = service("voicett-bench", {
            build: {
                builder: "DOCKERFILE",
                dockerfilePath: "Dockerfile",
                watchPatterns: BACKEND_WATCH_PATTERNS,
            },
            deploy: {
                startCommand: "/usr/local/bin/voicett-bench",
                overlapSeconds: 0,
                sleepApplication: true,
                restartPolicyType: "NEVER",
                multiRegionConfig: {
                    [REGION]: {
                        numReplicas: 1,
                    },
                },
            },
            volumeMounts: {
                "/data": benchData,
            },
            variables: {
                RAILWAY_RUN_UID: "0",
                GOMEMLIMIT: "128MiB",
                MALLOC_ARENA_MAX: "2",
                VOICEVOX_VVM_TIER: "commercial",
                BENCH_DATA_DIR: "/data/bench-tmp",
                BENCH_SCENARIO: "all",
                BENCH_NDJSON: "true",
                BENCH_DURATION: preserve(),
                BENCH_MIXED_DURATION: preserve(),
                BENCH_LABEL: preserve(),
                VOICEVOX_THREADS: preserve(),
                VOICEVOX_MAX_CONCURRENCY: preserve(),
                VOICEVOX_MAX_WORKERS: preserve(),
                VOICEVOX_CONCURRENT_SESSIONS: preserve(),
                VOICEVOX_CONCURRENT_PER_WORKER: preserve(),
                VOICEVOX_ORT_OPT_LEVEL: preserve(),
                VOICEVOX_MAX_RSS_MB: preserve(),
                SINGLE_ENGINE_MODE: preserve(),
            },
        });

        return project("voicett", {
            resources: [
                stagingData,
                benchData,
                stagingBot,
                benchRunner,
            ],
        });
    }

    throw new Error(`Unsupported Railway IaC environment: ${envName}`);
});
