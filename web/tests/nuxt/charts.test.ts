import { mountSuspended } from "@nuxt/test-utils/runtime";
import { describe, expect, test } from "vitest";
import { defineComponent, h, nextTick } from "vue";
import type { AdminDailyActivityResponse, AdminOverviewResponse } from "~~/shared/types/voicett";

import {
    ActivityHeatmap,
    AdminUsageBreakdownsSection,
    ChartKpiStrip,
    LineChart,
    StackedBarChart,
} from "#components";

const USkeletonStub = defineComponent({
    name: "USkeleton",
    setup(_, { attrs }) {
        return () => h("div", { ...attrs, "data-testid": "skeleton" });
    },
});

const UEmptyStub = defineComponent({
    name: "UEmpty",
    props: {
        description: { type: String, default: "" },
    },
    setup(props) {
        return () => h("div", { "data-testid": "empty" }, props.description);
    },
});

const UProgressStub = defineComponent({
    name: "UProgress",
    props: {
        modelValue: { type: Number, default: 0 },
        max: { type: Number, default: 100 },
    },
    setup(props) {
        return () =>
            h("div", {
                "data-testid": "progress",
                "data-value": String(props.modelValue),
                "data-max": String(props.max),
            });
    },
});

const UTooltipStub = defineComponent({
    name: "UTooltip",
    props: {
        text: { type: String, default: "" },
    },
    setup(props, { slots }) {
        return () => h("div", { "data-tooltip": props.text }, slots.default?.());
    },
});

const chartStubs = {
    USkeleton: USkeletonStub,
    UEmpty: UEmptyStub,
    UProgress: UProgressStub,
    UTooltip: UTooltipStub,
};

describe("Admin chart components", () => {
    test("LineChart splits dual-axis legend, toggles series, hides axis-bound badges, and restores all on sole click", async () => {
        const wrapper = await mountSuspended(LineChart, {
            global: { stubs: chartStubs },
            props: {
                title: "Requests & CPU",
                subtitle: "24h · UTC",
                labels: ["10:00", "11:00"],
                unit: "reqs",
                rightUnit: "ms",
                expectedKpis: 3,
                markers: [{ id: "dep-1", x: 1, label: "Deployed" }],
                markerLegendLabel: "Deploy",
                extraLegendBadge: {
                    label: "Errors (2)",
                    dotColor: "var(--chart-err)",
                    yAxis: "left",
                },
                series: [
                    {
                        id: "requests",
                        label: "Requests",
                        color: "var(--chart-1)",
                        values: [100, 200],
                        yAxis: "left",
                    },
                    {
                        id: "cpu_p50",
                        label: "CPU P50 (ms)",
                        color: "var(--chart-secondary)",
                        values: [1.5, 2.2],
                        yAxis: "right",
                    },
                ],
            },
        });

        try {
            const legendRow = wrapper.find("[data-chart-legend]");
            expect(legendRow.exists()).toBe(true);
            const leftGroup = legendRow.find('[data-axis-group="left"]');
            const rightGroup = legendRow.find('[data-axis-group="right"]');
            expect(leftGroup.exists()).toBe(true);
            expect(rightGroup.exists()).toBe(true);
            expect(leftGroup.text()).toContain("Requests");
            expect(leftGroup.text()).toContain("Errors (2)");
            expect(rightGroup.text()).toContain("Deploy (1)");
            expect(rightGroup.text()).toContain("CPU P50 (ms)");

            // Hide left-axis `Requests` -> hides left-axis error badge while keeping button positions stable.
            const reqBtn = wrapper.findAll("button").find((b) => b.text().includes("Requests"));
            expect(reqBtn).toBeDefined();
            await reqBtn!.trigger("click");
            await nextTick();

            expect(reqBtn!.attributes("aria-pressed")).toBe("false");
            expect(wrapper.text()).not.toContain("Errors (2)");
            expect(wrapper.text()).toContain("CPU P50 (ms)");

            // Clicking the sole remaining visible series restores all series.
            const cpuBtn = wrapper.findAll("button").find((b) => b.text().includes("CPU P50"));
            expect(cpuBtn!.attributes("title")).toBe("Show all series");
            await cpuBtn!.trigger("click");
            await nextTick();

            expect(reqBtn!.attributes("aria-pressed")).toBe("true");
            expect(wrapper.text()).toContain("Errors (2)");

            // Switching series IDs resets hidden state; isolating an all-null series shows filtered empty state.
            await wrapper.setProps({
                series: [
                    {
                        id: "populated",
                        label: "Populated",
                        color: "var(--chart-1)",
                        values: [10, 20],
                    },
                    {
                        id: "idle",
                        label: "Idle",
                        color: "var(--chart-2)",
                        values: [null, null],
                    },
                ],
            });
            await nextTick();
            const popBtn = wrapper.findAll("button").find((b) => b.text().includes("Populated"));
            await popBtn!.trigger("click");
            await nextTick();
            expect(wrapper.text()).toContain("No samples for selected series.");
        } finally {
            wrapper.unmount();
        }
    });

    test("ChartKpiStrip uses calm sentence-case labels and WCAG-compliant error tone", async () => {
        const wrapper = await mountSuspended(ChartKpiStrip, {
            global: { stubs: chartStubs },
            props: {
                items: [
                    { id: "total", label: "Total", value: "1,240", sub: "54.2% cache" },
                    {
                        id: "errors",
                        label: "Errors",
                        value: "3",
                        sub: "(0.2%)",
                        dotColor: "var(--chart-err)",
                        tone: "error",
                    },
                ],
            },
        });
        try {
            expect(wrapper.find(".text-micro").exists()).toBe(false);
            expect(wrapper.text()).toContain("Total");
            expect(wrapper.text()).toContain("54.2% cache");
            expect(wrapper.html()).toContain("text-rose-700");
        } finally {
            wrapper.unmount();
        }
    });

    test("LineChart omits KPI strip for compact Overview charts and renders KPI skeleton on load", async () => {
        const overviewStyle = await mountSuspended(LineChart, {
            global: { stubs: chartStubs },
            props: {
                title: "Peak memory",
                labels: ["10:00", "11:00"],
                unit: "MB",
                series: [{ id: "core", label: "Core", color: "var(--chart-1)", values: [40, 50] }],
            },
        });
        try {
            expect(overviewStyle.find(".text-micro").exists()).toBe(false);
            expect(overviewStyle.findComponent(ChartKpiStrip).exists()).toBe(false);
        } finally {
            overviewStyle.unmount();
        }

        const loadingChart = await mountSuspended(LineChart, {
            global: { stubs: chartStubs },
            props: {
                title: "CPU & Memory",
                labels: [],
                series: [],
                expectedKpis: 3,
                loading: true,
            },
        });
        try {
            expect(loadingChart.findAll("[aria-hidden='true']").length).toBeGreaterThan(0);
        } finally {
            loadingChart.unmount();
        }
    });

    test("StackedBarChart shows legend shares, hides error badges under series filter, and restores all on sole click", async () => {
        const wrapper = await mountSuspended(StackedBarChart, {
            global: { stubs: chartStubs },
            props: {
                title: "Requests by engine",
                labels: ["10:00", "11:00"],
                showLegendShare: true,
                errorCounts: [0, 2],
                series: [
                    {
                        id: "voicevox",
                        label: "VOICEVOX",
                        color: "var(--chart-1)",
                        values: [75, 0],
                    },
                    {
                        id: "chibi",
                        label: "Chibi-TTS",
                        color: "var(--chart-2)",
                        values: [25, 0],
                    },
                ],
            },
        });

        try {
            expect(wrapper.text()).toContain("75%");
            expect(wrapper.text()).toContain("25%");
            expect(wrapper.text()).toContain("Error slot");
            expect(wrapper.findAll("circle").length).toBe(1);

            const vvBtn = wrapper.findAll("button").find((b) => b.text().includes("VOICEVOX"));
            await vvBtn!.trigger("click");
            await nextTick();

            // Filtered view suppresses unfiltered error overlay dots & legend badge.
            expect(vvBtn!.attributes("aria-pressed")).toBe("false");
            expect(wrapper.text()).not.toContain("Error slot");
            expect(wrapper.findAll("circle").length).toBe(0);

            // Clicking sole remaining visible series restores all.
            const chibiBtn = wrapper.findAll("button").find((b) => b.text().includes("Chibi-TTS"));
            await chibiBtn!.trigger("click");
            await nextTick();
            expect(vvBtn!.attributes("aria-pressed")).toBe("true");
            expect(wrapper.text()).toContain("Error slot");
        } finally {
            wrapper.unmount();
        }
    });

    test("StackedBarChart formats currency prefix ticks/tooltips and renders <1% for tiny positive shares", async () => {
        const wrapper = await mountSuspended(StackedBarChart, {
            global: { stubs: chartStubs },
            props: {
                title: "Daily cost",
                subtitle: "30d · UTC · Core metered",
                labels: ["Dec 28", "Dec 29"],
                tooltipLabels: ["Dec 28, 2026 (UTC)", "Dec 29, 2026 (UTC) · Today"],
                valuePrefix: "$",
                showLegendShare: true,
                showPercentInTooltip: true,
                series: [
                    { id: "cpu", label: "vCPU", color: "var(--chart-1)", values: [0.02, 0.01] },
                    {
                        id: "memory",
                        label: "Memory",
                        color: "var(--chart-secondary)",
                        values: [0.1, 0.05],
                    },
                    {
                        id: "egress",
                        label: "Network egress",
                        color: "var(--chart-3)",
                        values: [0.0004, 0],
                    },
                ],
            },
        });

        try {
            const yTickTexts = wrapper.findAll("svg text").map((el) => el.text().trim());
            expect(yTickTexts).toContain("$0");
            expect(yTickTexts.some((t) => /^\$0\.\d+$/.test(t))).toBe(true);
            // Tiny positive egress share (0.0004 / 0.1804 = 0.22%) displays "<1%" in legend.
            expect(wrapper.text()).toContain("<1%");

            // Initial ArrowRight activates the latest slot (Dec 29 · Today); ArrowLeft moves to Dec 28.
            const svg = wrapper.find("svg");
            await svg.trigger("keydown", { key: "ArrowRight" });
            await nextTick();
            expect(wrapper.text()).toContain("Dec 29, 2026 (UTC) · Today");
            expect(wrapper.text()).toContain("$0.06");
            expect(wrapper.find(".sr-only").text()).toContain("Total $0.06");

            await svg.trigger("keydown", { key: "ArrowLeft" });
            await nextTick();
            expect(wrapper.text()).toContain("Dec 28, 2026 (UTC)");
            expect(wrapper.text()).toContain("$0.12");
            expect(wrapper.text()).toContain("$0.0004");
            // Live region announcement also carries the "$" prefix.
            expect(wrapper.find(".sr-only").text()).toContain("Total $0.12");
        } finally {
            wrapper.unmount();
        }
    });

    test("ActivityHeatmap switches metric peaks and formats sub-24h VC durations without 30m rounding jumps", async () => {
        const activity: AdminDailyActivityResponse = {
            timestamp: "2026-12-26T00:00:00Z",
            days: 30,
            total_requests: 120,
            active_days: 2,
            max_requests: 100,
            items: [
                {
                    day: "2026-12-24",
                    requests: 100,
                    cache_hits: 50,
                    errors: 0,
                    audio_ms_sum: 120_000,
                    active_vc_seconds: 600,
                    active_guilds: 2,
                },
                {
                    day: "2026-12-25",
                    requests: 20,
                    cache_hits: 10,
                    errors: 1,
                    audio_ms_sum: 60_000,
                    active_vc_seconds: 1_200,
                    active_guilds: 6,
                },
            ],
        };

        const wrapper = await mountSuspended(ActivityHeatmap, {
            global: { stubs: chartStubs },
            props: { activity },
        });
        try {
            // Total VC = 1800s (30m 0s) — must NOT jump to "1h".
            expect(wrapper.text()).toContain("30m 0s");
            expect(wrapper.text()).toContain("100 reqs");
            expect(wrapper.text()).toContain("Errors");

            const guildsBtn = wrapper.findAll("button").find((b) => b.text().trim() === "Guilds");
            expect(guildsBtn).toBeDefined();
            await guildsBtn!.trigger("click");
            await nextTick();

            expect(wrapper.text()).toContain("6 guilds");
        } finally {
            wrapper.unmount();
        }
    });

    test("AdminUsageBreakdownsSection clamps adoption progress, aligns <1% tooltip/legend shares, and avoids stale skeletons", async () => {
        const overview: AdminOverviewResponse = {
            timestamp: "2026-12-27T00:00:00Z",
            started_at: "2026-12-20T00:00:00Z",
            uptime_seconds: 1000,
            discord_connected: true,
            total_guilds: 5,
            active_guilds_24h: 2,
            active_guilds_7d: 4,
            chibi_loaded: true,
            audio_cache_max_bytes: 256 * 1024 * 1024,
            telemetry: {
                timestamp: "2026-12-27T00:00:00Z",
                runtime: {
                    residency: {
                        active_vcs: 0,
                        tier: "cold",
                        recent_vvms: 0,
                        single_engine_active: false,
                        policy: {
                            base_slots: 1,
                            max_slots: 4,
                            base_idle_ttl_seconds: 120,
                            burst_idle_ttl_seconds: 45,
                            max_rss_mb: 320,
                            purge_on_evict: true,
                            free_os_mem_on_idle: true,
                        },
                    },
                    parent_rss_mb: 32,
                    voicevox_running: false,
                    voicevox_rss_mb: 0,
                    voicevox_loaded_slots: 0,
                    ojt_running: false,
                    ojt_rss_mb: 0,
                },
                current_window: {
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
                },
                last_24h: {
                    requests: 500,
                    cache_hits: 250,
                    cache_hit_rate: 0.5,
                    errors: 1,
                    rtf: 0.25,
                    p50_ms: 200,
                    p95_ms: 400,
                    vvm_loads: 2,
                    vvm_evictions: 2,
                    peak_active_vcs: 1,
                    peak_parent_rss_mb: 35,
                    peak_voicevox_rss_mb: 240,
                    peak_ojt_rss_mb: 20,
                },
                last_7d: {
                    requests: 1500,
                    cache_hits: 750,
                    cache_hit_rate: 0.5,
                    errors: 2,
                    rtf: 0.25,
                    p50_ms: 210,
                    p95_ms: 420,
                    vvm_loads: 6,
                    vvm_evictions: 6,
                    peak_active_vcs: 2,
                    peak_parent_rss_mb: 38,
                    peak_voicevox_rss_mb: 250,
                    peak_ojt_rss_mb: 22,
                },
            },
            active_sessions: [],
            store: {
                configured_guilds: 2,
                // 1 / 501 = 0.2% -> must show "<1%" in both tooltip and legend
                guild_default_providers: { voicevox: 500, chibi: 0, openjtalk: 1 },
                auto_assign_guilds: 1,
                read_vc_members_only_guilds: 1,
                allow_member_dict_guilds: 2,
                auto_read_tiv_guilds: 2,
                total_user_prefs: 0,
                manual_user_prefs: 0,
                auto_user_prefs: 0,
                user_pref_providers: {},
                total_dict_entries: 12,
                // Exceeds configured_guilds (2) -> denominator guards with total_guilds (5) -> 80%, <= 100
                dict_guilds: 4,
                popular_voices: [],
                audio_cache: {
                    total_bytes: 12 * 1024 * 1024,
                    window_bytes: 2 * 1024 * 1024,
                    main_bytes: 10 * 1024 * 1024,
                    total_entries: 120,
                    window_entries: 20,
                    main_entries: 100,
                    max_entries: 1000,
                },
            },
        };

        const wrapper = await mountSuspended(AdminUsageBreakdownsSection, {
            global: { stubs: chartStubs },
            props: {
                overview,
                range: "24h",
                cacheSummary: {
                    requests: 500,
                    cacheHits: 250,
                    synthesized: 249,
                    errors: 1,
                    hitRate: 0.5,
                },
                pending: false,
                cachePending: false,
            },
        });
        try {
            // Every UProgress value must stay strictly within [0, 100].
            const progressBars = wrapper.findAll('[data-testid="progress"]');
            expect(progressBars.length).toBeGreaterThan(0);
            for (const bar of progressBars) {
                const val = Number(bar.attributes("data-value"));
                expect(val).toBeGreaterThanOrEqual(0);
                expect(val).toBeLessThanOrEqual(100);
            }

            // Tiny positive segment (1 / 501) shows "<1%" in BOTH legend and tooltip,
            // and Custom dictionary clamps to 80% (4 / 5 total_guilds) rather than 200%.
            expect(wrapper.text()).toMatch(/OJT\s*<1%\s*\(1\)/);
            expect(wrapper.text()).toMatch(/Errors\s*1\s*<1%/);
            expect(wrapper.text()).toMatch(/Custom dictionary\s*80%/);
            const tooltips = wrapper
                .findAll("[data-tooltip]")
                .map((el) => el.attributes("data-tooltip") ?? "");
            expect(tooltips).toContain("Open JTalk: 1 (<1%)");

            // Empty user preferences hides "0 manual · 0 auto-assigned".
            expect(wrapper.text()).toContain("No user preferences yet.");
            expect(wrapper.text()).not.toContain("0 manual");

            // When overview fails/is null and pending is false, no permanent skeletons remain.
            await wrapper.setProps({ overview: null, pending: false });
            await nextTick();
            expect(wrapper.findAll('[data-testid="skeleton"]').length).toBe(0);
        } finally {
            wrapper.unmount();
        }
    });
});
