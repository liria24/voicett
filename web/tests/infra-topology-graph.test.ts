import { describe, expect, it } from "vitest";

import {
    buildInfraTopologyGraph,
    defaultTopologyNodeForScope,
} from "../app/utils/infra-topology-graph";
import type { OverviewEnvelope } from "../shared/types/dashboard";
import type { CloudflareInfraSnapshot, RailwayInfraSnapshot } from "../shared/types/infra";

function makeCore(overrides: Partial<RailwayInfraSnapshot> = {}): RailwayInfraSnapshot {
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

function makeWeb(overrides: Partial<CloudflareInfraSnapshot> = {}): CloudflareInfraSnapshot {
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

function makeOverview(): OverviewEnvelope {
    const emptyWindow = {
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
    };

    return {
        online: true,
        latency_ms: 18,
        checked_at: "2026-12-25T08:00:00Z",
        health: null,
        overview: {
            timestamp: "2026-12-25T08:00:00Z",
            started_at: "2026-12-25T07:00:00Z",
            discord_connected: true,
            uptime_seconds: 3600,
            chibi_loaded: false,
            audio_cache_max_bytes: 256 * 1024 * 1024,
            total_guilds: 48,
            active_guilds_24h: 12,
            active_guilds_7d: 19,
            active_sessions: [
                {
                    guild_id: "1",
                    guild_name: "Test Guild",
                    guild_icon_url: "",
                    voice_channel_id: "vc-1",
                    text_channel_id: "tc-1",
                    member_count: 3,
                    queue_depth: 0,
                    auto_read_vc_chat: true,
                    duration_seconds: 120,
                },
            ],
            store: {
                configured_guilds: 10,
                guild_default_providers: { voicevox: 10 },
                auto_assign_guilds: 5,
                read_vc_members_only_guilds: 2,
                allow_member_dict_guilds: 8,
                auto_read_tiv_guilds: 3,
                total_user_prefs: 20,
                manual_user_prefs: 10,
                auto_user_prefs: 10,
                user_pref_providers: { voicevox: 20 },
                total_dict_entries: 50,
                dict_guilds: 4,
                popular_voices: [],
                audio_cache: {
                    total_bytes: 1024,
                    main_bytes: 512,
                    window_bytes: 512,
                    total_entries: 10,
                    main_entries: 5,
                    window_entries: 5,
                    max_entries: 1000,
                },
            },
            telemetry: {
                timestamp: "2026-12-25T08:00:00Z",
                last_24h: {
                    ...emptyWindow,
                    requests: 100,
                    cache_hits: 40,
                    cache_hit_rate: 0.4,
                    rtf: 0.12,
                    p50_ms: 40,
                    p95_ms: 80,
                },
                last_7d: {
                    ...emptyWindow,
                    requests: 500,
                    cache_hits: 200,
                    cache_hit_rate: 0.4,
                    rtf: 0.12,
                    p50_ms: 40,
                    p95_ms: 80,
                },
                current_window: emptyWindow,
                runtime: {
                    parent_rss_mb: 42,
                    voicevox_running: false,
                    voicevox_rss_mb: 0,
                    voicevox_loaded_slots: 0,
                    ojt_running: false,
                    ojt_rss_mb: 0,
                    residency: {
                        active_vcs: 1,
                        tier: "1",
                        single_engine_active: false,
                        child_budget_mb: 256,
                        recent_vvms: 0,
                        policy: {
                            base_slots: 1,
                            max_slots: 2,
                            base_idle_ttl_seconds: 120,
                            burst_idle_ttl_seconds: 60,
                            max_rss_mb: 256,
                            purge_on_evict: true,
                            free_os_mem_on_idle: true,
                        },
                    },
                },
            },
        },
    };
}

describe("buildInfraTopologyGraph", () => {
    it("auto-lays out all 8 nodes (including Discord) and 7 edges with inferred ports", () => {
        const graph = buildInfraTopologyGraph({
            core: makeCore(),
            web: makeWeb(),
            overview: makeOverview(),
            scope: "all",
            snapshotNowMs: Date.parse("2026-12-25T08:00:00Z"),
        });

        expect(graph.nodes).toHaveLength(8);
        expect(graph.edges).toHaveLength(7);
        expect(graph.nodes.every((n) => !n.dimmed)).toBe(true);
        expect(graph.edges.every((e) => e.path.startsWith("M "))).toBe(true);

        const coreEdge = graph.edges.find((e) => e.id === "worker-core");
        expect(coreEdge?.label).toBe("OIDC");
        expect(coreEdge?.fromSide).toBe("right");
        expect(coreEdge?.toSide).toBe("left");

        const volEdge = graph.edges.find((e) => e.id === "core-volume");
        expect(volEdge?.label).toBe("/data");
        expect(volEdge?.fromSide).toBe("bottom");
        expect(volEdge?.toSide).toBe("top");

        const discordEdge = graph.edges.find((e) => e.id === "core-discord");
        expect(discordEdge?.label).toBe("WS / Voice");
        expect(discordEdge?.bidirectional).toBe(true);
        expect(discordEdge?.fromSide).toBe("right");
        expect(discordEdge?.toSide).toBe("left");

        const discordNode = graph.nodes.find((n) => n.id === "discord");
        expect(discordNode?.metric).toContain("Connected");
        expect(discordNode?.metric).toContain("1 VC");
        expect(discordNode?.metric).toContain("48 guilds");
        expect(discordNode?.inspector.rows?.some((r) => r.label === "Active VCs")).toBe(true);
    });

    it("includes Discord in Core scope focus and dims Web-only nodes", () => {
        const graph = buildInfraTopologyGraph({
            core: makeCore(),
            web: makeWeb(),
            scope: "core",
        });

        const coreNode = graph.nodes.find((n) => n.id === "core");
        const volumeNode = graph.nodes.find((n) => n.id === "volume");
        const discordNode = graph.nodes.find((n) => n.id === "discord");
        const workerNode = graph.nodes.find((n) => n.id === "worker");

        expect(coreNode?.dimmed).toBe(false);
        expect(volumeNode?.dimmed).toBe(false);
        expect(discordNode?.dimmed).toBe(false);
        expect(workerNode?.dimmed).toBe(true);
        expect(graph.focusBounds.left).toBe(coreNode?.x);
        expect(graph.focusBounds.right).toBe((discordNode?.x ?? 0) + (discordNode?.width ?? 0));
        expect(defaultTopologyNodeForScope("core")).toBe("core");
    });

    it("gracefully handles null snapshots and uncached overview", () => {
        const graph = buildInfraTopologyGraph({
            core: null,
            web: null,
            overview: null,
            scope: "web",
        });

        const discordNode = graph.nodes.find((n) => n.id === "discord");
        expect(discordNode?.dimmed).toBe(true);
        expect(discordNode?.metric).toBe("Gateway & Voice UDP");
        expect(discordNode?.inspector.note).toContain("cached Overview");
        expect(defaultTopologyNodeForScope("web")).toBe("worker");
    });
});
