import { describe, expect, it } from "vitest";

import {
    buildInfraTopologyGraph,
    defaultTopologyNodeForScope,
} from "../app/utils/infra-topology-graph";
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

describe("buildInfraTopologyGraph", () => {
    it("builds all 7 infrastructure nodes and 6 valid SVG edges for full scope", () => {
        const graph = buildInfraTopologyGraph({
            core: makeCore(),
            web: makeWeb(),
            scope: "all",
            snapshotNowMs: Date.parse("2026-12-25T08:00:00Z"),
        });

        expect(graph.nodes).toHaveLength(7);
        expect(graph.edges).toHaveLength(6);
        expect(graph.nodes.every((n) => !n.dimmed)).toBe(true);
        expect(graph.edges.every((e) => e.path.startsWith("M "))).toBe(true);
        expect(graph.edges.find((e) => e.id === "worker-core")?.label).toBe("OIDC");
        expect(graph.edges.find((e) => e.id === "core-volume")?.label).toBe("/data");
        expect(graph.bounds.right).toBeGreaterThan(graph.bounds.left);
        expect(graph.bounds.bottom).toBeGreaterThan(graph.bounds.top);
    });

    it("dims Web nodes and narrows focusBounds when scoped to core", () => {
        const graph = buildInfraTopologyGraph({
            core: makeCore(),
            web: makeWeb(),
            scope: "core",
        });

        const coreNode = graph.nodes.find((n) => n.id === "core");
        const volumeNode = graph.nodes.find((n) => n.id === "volume");
        const workerNode = graph.nodes.find((n) => n.id === "worker");

        expect(coreNode?.dimmed).toBe(false);
        expect(volumeNode?.dimmed).toBe(false);
        expect(workerNode?.dimmed).toBe(true);
        expect(graph.focusBounds.left).toBe(coreNode?.x);
        expect(defaultTopologyNodeForScope("core")).toBe("core");
    });

    it("dims Core nodes when scoped to web and tolerates null snapshots", () => {
        const graph = buildInfraTopologyGraph({
            core: null,
            web: null,
            scope: "web",
        });

        expect(graph.nodes.find((n) => n.id === "worker")?.dimmed).toBe(false);
        expect(graph.nodes.find((n) => n.id === "core")?.dimmed).toBe(true);
        expect(graph.nodes.find((n) => n.id === "volume")?.dimmed).toBe(true);
        expect(defaultTopologyNodeForScope("web")).toBe("worker");
    });
});
