import { afterEach, beforeEach, describe, expect, test } from "vitest";

import { adminClientCache } from "../app/utils/admin-cache";
import type { CloudflareCostSnapshot } from "../shared/types/cloudflare";
import type { OverviewEnvelope } from "../shared/types/dashboard";
import type { RailwayCostSnapshot } from "../shared/types/railway";
import type { AdminSecuritySnapshot } from "../shared/types/security";
import type {
    SourceControlPackagesSnapshot,
    SourceControlSnapshot,
} from "../shared/types/source-control";
import type {
    AdminChangelogListResponse,
    AdminDailyActivityResponse,
    AdminFeedbackListResponse,
    AdminGuildsResponse,
    AdminPresenceResponse,
    AdminTimeSeriesResponse,
    AdminUptimeResponse,
} from "../shared/types/voicett";

const originalWindow = (globalThis as { window?: unknown }).window;

beforeEach(() => {
    (globalThis as { window?: unknown }).window = {};
    adminClientCache.clearAll();
});

afterEach(() => {
    adminClientCache.clearAll();
    if (originalWindow === undefined) {
        delete (globalThis as { window?: unknown }).window;
    } else {
        (globalThis as { window?: unknown }).window = originalWindow;
    }
});

describe("adminClientCache.clearAll and dedup (WB-M21)", () => {
    test("clearAll wipes every cached admin slice and resets selectedUptimeWindow", () => {
        adminClientCache.setOverview({
            online: true,
            latency_ms: 10,
            checked_at: "2026-12-24T00:00:00Z",
            health: null,
            overview: null,
        } satisfies OverviewEnvelope);
        adminClientCache.setSeries("24h", {
            timestamp: "2026-12-24T00:00:00Z",
            range: "24h",
            buckets: [],
        } satisfies AdminTimeSeriesResponse);
        adminClientCache.setGuilds("7d", {
            timestamp: "2026-12-24T00:00:00Z",
            range: "7d",
            total_guilds: 0,
            guilds: [],
        } satisfies AdminGuildsResponse);
        adminClientCache.setUptime("90d", {
            timestamp: "2026-12-24T00:00:00Z",
            window: "90d",
            has_data: false,
            overall_pct: 100,
            total_downtime_minutes: 0,
            buckets: [],
        } satisfies AdminUptimeResponse);
        adminClientCache.setSelectedUptimeWindow("90d");
        adminClientCache.setDailyActivity({
            timestamp: "2026-12-24T00:00:00Z",
            days: 365,
            total_requests: 0,
            active_days: 0,
            max_requests: 0,
            items: [],
        } satisfies AdminDailyActivityResponse);
        adminClientCache.setRailway("24h", {
            configured: false,
            available: false,
            cached: false,
            range: "24h",
            fetched_at: "2026-12-24T00:00:00Z",
            base_plan_usd: 0,
            metered_monthly_usd: 0,
            metered_cycle_usd: 0,
            overage_monthly_usd: 0,
            overage_cycle_usd: 0,
            current_cycle_usd: 0,
            estimated_monthly_usd: 0,
            breakdown: [],
            metrics: [],
            volume: null,
            latest_deployment: null,
        } satisfies RailwayCostSnapshot);
        adminClientCache.setCloudflareSummary({
            configured: true,
            available: true,
            cached: false,
            range: "24h",
            plan: "paid",
            script_name: "voicett-web",
            fetched_at: "2026-12-24T00:00:00Z",
            base_plan_usd: 5,
            overage_monthly_usd: 0,
            overage_cycle_usd: 0,
            current_cycle_usd: 5,
            estimated_monthly_usd: 5,
            breakdown: [],
            worker_summary: null,
            d1: null,
            metrics: [],
            deployments: [],
            latest_deployment: null,
        } satisfies CloudflareCostSnapshot);
        // Summary slot must stay isolated from the 24h chart range slot.
        expect(adminClientCache.getCloudflare("24h")).toBeNull();
        expect(adminClientCache.getCloudflareSummary()?.estimated_monthly_usd).toBe(5);
        adminClientCache.setFeedback("open", {
            timestamp: "2026-12-24T00:00:00Z",
            status: "open",
            counts: { open: 0, resolved: 0, total: 0 },
            items: [],
        } satisfies AdminFeedbackListResponse);
        adminClientCache.setChangelog("all", {
            timestamp: "2026-12-24T00:00:00Z",
            status: "all",
            counts: { draft: 0, published: 0, archived: 0, total: 0 },
            items: [],
        } satisfies AdminChangelogListResponse);
        adminClientCache.setSourceControl("open", {
            configured: false,
            available: false,
            can_write: false,
            fetched_at: "2026-12-24T00:00:00Z",
            cached: false,
            state: "open",
            repo: { owner: "liria24", name: "voicett", full_name: "liria24/voicett", url: "" },
            repos: [],
            pull_requests: [],
            issues: [],
            dependency_prs: [],
            ci_runs: [],
            security_alerts: [],
            security_sources: [],
        } satisfies SourceControlSnapshot);
        adminClientCache.setSourceControlPackages({
            configured: false,
            available: false,
            fetched_at: "2026-12-24T00:00:00Z",
            cached: false,
            repo: "liria24/voicett",
            repos: [],
            manifests_read: [],
            summary: {
                total_direct: 0,
                outdated: 0,
                major: 0,
                minor: 0,
                patch: 0,
                prerelease: 0,
                up_to_date: 0,
                unknown: 0,
                osv_vulnerabilities: 0,
            },
            dependencies: [],
            osv_alerts: [],
            osv_status: { source: "osv", status: "unavailable", count: 0 },
            truncated_lookups: false,
        } satisfies SourceControlPackagesSnapshot);
        adminClientCache.setSecurity("active", {
            timestamp: "2026-12-24T00:00:00Z",
            status_filter: "active",
            counts: {
                open_critical: 0,
                open_high: 0,
                open_medium: 0,
                open_low: 0,
                open_total: 0,
                acknowledged_total: 0,
                resolved_total: 0,
                false_positive_total: 0,
            },
            events_24h: 0,
            monitor: {
                webhook_configured: false,
                alert_min_severity: "high",
                railway_monthly_usd_threshold: 15,
                baseline_initialized: false,
                allowed_countries: [],
            },
            incidents: [],
            recent_events: [],
            known_origins: [],
            bot_security: null,
        } satisfies AdminSecuritySnapshot);
        adminClientCache.setPresence({
            timestamp: "2026-12-26T00:00:00Z",
            presence: {
                status: "online",
                activity_type: "custom",
                activity_text: "Let me in with /join",
            },
            default_presence: {
                status: "online",
                activity_type: "custom",
                activity_text: "Let me in with /join",
            },
            is_default: true,
            discord_connected: true,
            applied_live: true,
            pending_sync: false,
        } satisfies AdminPresenceResponse);

        expect(adminClientCache.getOverview()).not.toBeNull();
        expect(adminClientCache.getSelectedUptimeWindow()).toBe("90d");

        adminClientCache.clearAll();

        expect(adminClientCache.getOverview()).toBeNull();
        expect(adminClientCache.getSeries("24h")).toBeNull();
        expect(adminClientCache.getGuilds("7d")).toBeNull();
        expect(adminClientCache.getUptime("90d")).toBeNull();
        expect(adminClientCache.getDailyActivity()).toBeNull();
        expect(adminClientCache.getRailway("24h")).toBeNull();
        expect(adminClientCache.getRailwaySummary()).toBeNull();
        expect(adminClientCache.getCloudflare("24h")).toBeNull();
        expect(adminClientCache.getCloudflareSummary()).toBeNull();
        expect(adminClientCache.getFeedback("open")).toBeNull();
        expect(adminClientCache.getChangelog("all")).toBeNull();
        expect(adminClientCache.getSourceControl("open")).toBeNull();
        expect(adminClientCache.getSourceControlPackages()).toBeNull();
        expect(adminClientCache.getSecurity("active")).toBeNull();
        expect(adminClientCache.getPresence()).toBeNull();
        expect(adminClientCache.getSelectedUptimeWindow()).toBe("72h");
    });

    test("dedup coalesces overlapping requests and clears entries after clearAll", async () => {
        let calls = 0;
        let resolveFirst!: (val: string) => void;
        const firstPromise = adminClientCache.dedup(
            "test-key",
            () =>
                new Promise<string>((resolve) => {
                    calls++;
                    resolveFirst = resolve;
                }),
        );
        const secondPromise = adminClientCache.dedup("test-key", async () => {
            calls++;
            return "second";
        });
        expect(firstPromise).toBe(secondPromise);
        expect(calls).toBe(1);

        // clearAll removes the in-flight map entry so a fresh session starts cleanly.
        adminClientCache.clearAll();
        const thirdPromise = adminClientCache.dedup("test-key", async () => {
            calls++;
            return "fresh";
        });
        expect(calls).toBe(2);
        expect(await thirdPromise).toBe("fresh");

        resolveFirst("first");
        expect(await firstPromise).toBe("first");
    });

    test("keyed clearRailway evicts shared summary when the cleared key populated it", () => {
        const snapshot24h: RailwayCostSnapshot = {
            configured: true,
            available: true,
            cached: false,
            range: "24h",
            fetched_at: "2026-12-24T00:00:00Z",
            base_plan_usd: 5,
            metered_monthly_usd: 1,
            metered_cycle_usd: 0.5,
            overage_monthly_usd: 0,
            overage_cycle_usd: 0,
            current_cycle_usd: 5,
            estimated_monthly_usd: 5,
            breakdown: [],
            metrics: [],
            volume: null,
            latest_deployment: null,
        };
        adminClientCache.setRailway("24h", snapshot24h);
        expect(adminClientCache.getRailwaySummary()?.range).toBe("24h");

        adminClientCache.clearRailway("24h");
        expect(adminClientCache.getRailway("24h")).toBeNull();
        expect(adminClientCache.getRailwaySummary()).toBeNull();

        // Independent setSummary is not cleared by unrelated keyed clear.
        adminClientCache.setRailwaySummary(snapshot24h);
        adminClientCache.clearRailway("7d");
        expect(adminClientCache.getRailwaySummary()?.range).toBe("24h");
    });

    test("getClearEpoch increments on clearAll and stays stable across normal writes", () => {
        const initialEpoch = adminClientCache.getClearEpoch();
        adminClientCache.setOverview({
            online: true,
            latency_ms: 10,
            checked_at: "2026-12-24T00:00:00Z",
            health: null,
            overview: null,
        } satisfies OverviewEnvelope);
        expect(adminClientCache.getClearEpoch()).toBe(initialEpoch);

        adminClientCache.clearAll();
        expect(adminClientCache.getClearEpoch()).toBe(initialEpoch + 1);
    });
});
