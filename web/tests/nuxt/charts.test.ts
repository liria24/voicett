import { mountSuspended } from "@nuxt/test-utils/runtime";
import { describe, expect, test } from "vitest";
import { defineComponent, h, nextTick } from "vue";
import type { AdminDailyActivityResponse } from "~~/shared/types/voicett";

import { ActivityHeatmap, LineChart, StackedBarChart } from "#components";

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

const chartStubs = {
    USkeleton: USkeletonStub,
    UEmpty: UEmptyStub,
};

describe("Admin chart components", () => {
    test("LineChart supports legend toggling, sole-series restore-all, axis promotion, and all-null empty state", async () => {
        const wrapper = await mountSuspended(LineChart, {
            global: { stubs: chartStubs },
            props: {
                title: "Requests & CPU",
                subtitle: "24h · UTC",
                labels: ["10:00", "11:00"],
                leftAxisLabel: "reqs",
                rightAxisLabel: "ms",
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
            expect(wrapper.text()).toContain("Errors (2)");
            expect(wrapper.text()).toContain("reqs");
            expect(wrapper.text()).toContain("ms");

            // Hide left-axis `Requests` -> promotes right axis label and hides left-axis error badge.
            const reqBtn = wrapper.findAll("button").find((b) => b.text().includes("Requests"));
            expect(reqBtn).toBeDefined();
            await reqBtn!.trigger("click");
            await nextTick();

            expect(reqBtn!.attributes("aria-pressed")).toBe("false");
            expect(wrapper.text()).not.toContain("Errors (2)");
            expect(wrapper.text()).not.toContain("reqs");
            expect(wrapper.text()).toContain("ms");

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

    test("LineChart omits axis-label row when labels are not explicitly passed and renders KPI skeleton on load", async () => {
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
        } finally {
            overviewStyle.unmount();
        }

        const loadingChart = await mountSuspended(LineChart, {
            global: { stubs: chartStubs },
            props: {
                title: "CPU & Memory",
                labels: [],
                series: [],
                expectedKpis: 4,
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
});
