import type { OverviewEnvelope } from "../../shared/types/dashboard";
import type { CloudflareInfraSnapshot, RailwayInfraSnapshot } from "../../shared/types/infra";
import type { AdminOverviewResponse, TelemetryWindowSummary } from "../../shared/types/voicett";

export function makeTelemetryWindow(
    overrides: Partial<TelemetryWindowSummary> = {},
): TelemetryWindowSummary {
    return {
        requests: 0,
        cache_hits: 0,
        cache_hit_rate: 0,
        errors: 0,
        rtf: 0,
        p50_ms: 0,
        p95_ms: 0,
        vvm_loads: 0,
        vvm_evictions: 0,
        peak_active_vcs: 0,
        peak_parent_rss_mb: 0,
        peak_voicevox_rss_mb: 0,
        peak_ojt_rss_mb: 0,
        ...overrides,
    };
}

export function makeAdminOverview(
    overrides: Partial<AdminOverviewResponse> = {},
): AdminOverviewResponse {
    const empty = makeTelemetryWindow();
    return {
        timestamp: "2026-12-28T01:00:00Z",
        started_at: "2026-12-27T01:00:00Z",
        uptime_seconds: 86400,
        discord_connected: true,
        total_guilds: 12,
        active_guilds_24h: 4,
        active_guilds_7d: 8,
        chibi_loaded: false,
        audio_cache_max_bytes: 256 * 1024 * 1024,
        telemetry: {
            timestamp: "2026-12-28T01:00:00Z",
            runtime: {
                residency: {
                    active_vcs: 1,
                    tier: "warm",
                    recent_vvms: 2,
                    single_engine_active: false,
                    child_budget_mb: 256,
                    policy: {
                        base_slots: 2,
                        max_slots: 4,
                        base_idle_ttl_seconds: 120,
                        burst_idle_ttl_seconds: 30,
                        max_rss_mb: 256,
                        purge_on_evict: true,
                        free_os_mem_on_idle: true,
                    },
                },
                parent_rss_mb: 22.4,
                voicevox_running: true,
                voicevox_rss_mb: 145.2,
                voicevox_loaded_slots: 2,
                ojt_running: false,
                ojt_rss_mb: 0,
            },
            current_window: empty,
            last_24h: makeTelemetryWindow({ requests: 100, cache_hits: 40, cache_hit_rate: 0.4 }),
            last_7d: makeTelemetryWindow({ requests: 500, cache_hits: 200, cache_hit_rate: 0.4 }),
        },
        active_sessions: [],
        store: {
            configured_guilds: 12,
            guild_default_providers: { voicevox: 10, openjtalk: 2 },
            auto_assign_guilds: 6,
            read_vc_members_only_guilds: 3,
            allow_member_dict_guilds: 5,
            auto_read_tiv_guilds: 4,
            total_user_prefs: 20,
            manual_user_prefs: 10,
            auto_user_prefs: 10,
            user_pref_providers: { voicevox: 20 },
            total_dict_entries: 50,
            dict_guilds: 4,
            popular_voices: [],
            audio_cache: {
                total_bytes: 1024 * 1024,
                main_bytes: 768 * 1024,
                window_bytes: 256 * 1024,
                total_entries: 12,
                main_entries: 9,
                window_entries: 3,
                max_entries: 500,
            },
        },
        ...overrides,
    };
}

export function makeOverviewEnvelope(
    overviewOverrides: Partial<AdminOverviewResponse> = {},
): OverviewEnvelope {
    return {
        online: true,
        latency_ms: 18,
        checked_at: "2026-12-25T08:00:00Z",
        health: null,
        overview: makeAdminOverview(overviewOverrides),
    };
}

export function makeRailwayInfraSnapshot(
    overrides: Partial<RailwayInfraSnapshot> = {},
): RailwayInfraSnapshot {
    return {
        configured: true,
        available: true,
        fetched_at: "2026-12-25T08:00:00Z",
        cached: false,
        project_id: "proj-1",
        environment_id: "env-1",
        service_id: "svc-1",
        dashboard_url: "https://railway.com/project/proj-1",
        service: {
            id: "svc-1",
            service_name: "voicett",
            region: "asia-southeast1",
            builder: "DOCKERFILE",
            dockerfile_path: "Dockerfile",
            build_command: null,
            start_command: null,
            root_directory: null,
            watch_patterns: [],
            healthcheck_path: "/health",
            healthcheck_timeout: 30,
            draining_seconds: 30,
            overlap_seconds: 0,
            sleep_application: false,
            restart_policy_type: "ON_FAILURE",
            restart_policy_max_retries: 3,
            uses_config_as_code: true,
            railway_config_file: ".railway/railway.ts",
            source_repo: "liria24/voicett",
            source_image: null,
            configured_replicas: 1,
            configured_regions: ["asia-southeast1"],
            running_instances: [{ id: "inst-1", region: "asia-southeast1", status: "RUNNING" }],
            domains: [],
        },
        volume: {
            id: "vol-1",
            name: "voicett-data",
            mount_path: "/data",
            region: "asia-southeast1",
            state: "ACTIVE",
            current_size_mb: 128,
            size_mb: 512,
            usage_ratio: 0.25,
        },
        latest_deployment: {
            id: "dep-1",
            status: "SUCCESS",
            created_at: "2026-12-25T07:55:00Z",
            updated_at: "2026-12-25T07:56:00Z",
            static_url: null,
            commit_hash: "dd07fdc2f634",
            commit_message: "deploy",
            commit_author: "liria",
            branch: "main",
            repo: "liria24/voicett",
            commit_url: null,
            reason: null,
            creator_name: null,
            instances: [],
        },
        deployments: [],
        env_keys: { available: true, total_count: 10, keys: ["DISCORD_TOKEN"] },
        ...overrides,
    };
}

export function makeCloudflareInfraSnapshot(
    overrides: Partial<CloudflareInfraSnapshot> = {},
): CloudflareInfraSnapshot {
    return {
        configured: true,
        available: true,
        fetched_at: "2026-12-25T08:00:00Z",
        cached: false,
        account_id: "acct-1",
        script_name: "voicett-web",
        plan: "free",
        dashboard_url: "https://dash.cloudflare.com/acct-1/workers",
        settings_available: true,
        compatibility_date: "2026-12-24",
        compatibility_flags: ["nodejs_als"],
        placement_mode: "smart",
        cron_schedules: ["* * * * *"],
        bindings: [{ name: "DB", type: "d1", detail: "D1 SQLite" }],
        worker_summary: {
            requests: 12400,
            errors: 0,
            subrequests: 320,
            cpu_p50_ms: 2.4,
            cpu_p99_ms: 14.2,
        },
        d1: {
            database_size_bytes: 2 * 1024 * 1024,
            storage_limit_bytes: 5 * 1024 * 1024 * 1024,
            usage_ratio: 0.0004,
            read_queries: 5000,
            write_queries: 250,
            rows_read: 40000,
            rows_written: 1200,
        },
        latest_deployment: null,
        deployments: [],
        integrations: [
            { id: "voicett_api", label: "Core API", configured: true, detail: "OIDC" },
            { id: "github_app", label: "GitHub App", configured: true, detail: "Connected" },
        ],
        ...overrides,
    };
}
