import { mountSuspended } from "@nuxt/test-utils/runtime";
import { describe, expect, test } from "vitest";
import type { AdminOverviewResponse, TelemetryWindowSummary } from "~~/shared/types/voicett";

import { AdminOverviewRuntimeSection, AdminUsagePrewarmSection } from "#components";

import { makeAdminOverview, makeTelemetryWindow } from "../helpers/fixtures";
import { chartUiStubs } from "../helpers/nuxt-ui-stubs";

const globalConfig = {
    stubs: chartUiStubs,
};

function makeOverview(
    prewarm24h?: TelemetryWindowSummary["prewarm"],
    prewarmCurrent?: TelemetryWindowSummary["prewarm"],
    prewarm7d?: TelemetryWindowSummary["prewarm"],
): AdminOverviewResponse {
    const base = makeAdminOverview();
    return {
        ...base,
        telemetry: {
            ...base.telemetry,
            current_window: makeTelemetryWindow({ prewarm: prewarmCurrent }),
            last_24h: makeTelemetryWindow({ prewarm: prewarm24h }),
            last_7d: makeTelemetryWindow({ prewarm: prewarm7d ?? prewarm24h }),
        },
    };
}

describe("AdminUsagePrewarmSection", () => {
    test("renders empty state when no prewarm telemetry has been recorded", async () => {
        const wrapper = await mountSuspended(AdminUsagePrewarmSection, {
            props: {
                overview: makeOverview(undefined, undefined),
                range: "24h",
                pending: false,
            },
            global: globalConfig,
        });
        try {
            expect(wrapper.text()).toContain("Predictive prewarm");
            expect(wrapper.text()).toContain(
                "No predictive prewarm events recorded in this window.",
            );
        } finally {
            wrapper.unmount();
        }
    });

    test("renders merged hit rate and per-trigger breakdown rows without extra requests", async () => {
        const wrapper = await mountSuspended(AdminUsagePrewarmSection, {
            props: {
                overview: makeOverview(
                    {
                        attempts: 8,
                        hits: 6,
                        hit_rate: 0.75,
                        skipped_guard: 1,
                        skipped_cooldown: 2,
                        errors: 0,
                        by_source: {
                            join_predict: {
                                attempts: 5,
                                hits: 4,
                                hit_rate: 0.8,
                                skipped_guard: 1,
                                skipped_cooldown: 0,
                                errors: 0,
                            },
                            typing: {
                                attempts: 3,
                                hits: 2,
                                hit_rate: 0.667,
                                skipped_guard: 0,
                                skipped_cooldown: 2,
                                errors: 0,
                            },
                        },
                    },
                    {
                        attempts: 2,
                        hits: 2,
                        hit_rate: 1,
                        skipped_guard: 0,
                        skipped_cooldown: 0,
                        errors: 0,
                        by_source: {
                            queue_next: {
                                attempts: 2,
                                hits: 2,
                                hit_rate: 1,
                                skipped_guard: 0,
                                skipped_cooldown: 0,
                                errors: 0,
                            },
                        },
                    },
                ),
                range: "24h",
                pending: false,
            },
            global: globalConfig,
        });
        try {
            const text = wrapper.text();
            expect(text).toContain("80.0%");
            expect(text).toContain("Join predict");
            expect(text).toContain("Typing");
            expect(text).toContain("Queue next");
            expect(text).not.toContain("Voice change");
        } finally {
            wrapper.unmount();
        }
    });
});

describe("AdminOverviewRuntimeSection prewarm summary", () => {
    test("appends 24h prewarm hit rate to VOICEVOX detail only when attempts > 0", async () => {
        const withoutPrewarm = await mountSuspended(AdminOverviewRuntimeSection, {
            props: { overview: makeOverview(undefined, undefined) },
            global: globalConfig,
        });
        try {
            expect(withoutPrewarm.text()).toContain("2 / 4 slots · 256 MB cap");
            expect(withoutPrewarm.text()).not.toContain("prewarm hit");
        } finally {
            withoutPrewarm.unmount();
        }

        const withPrewarm = await mountSuspended(AdminOverviewRuntimeSection, {
            props: {
                overview: makeOverview({
                    attempts: 10,
                    hits: 8,
                    hit_rate: 0.8,
                    skipped_guard: 0,
                    skipped_cooldown: 0,
                    errors: 0,
                }),
            },
            global: globalConfig,
        });
        try {
            const text = withPrewarm.text();
            expect(text).toContain("256 MB budget");
            expect(text).not.toContain("384 MB limit");
            expect(text).toContain(
                "2 / 4 slots · 256 MB cap · 2 recent VVMs (2m) · 0 loads · 0 evictions · 80% prewarm hit",
            );
            expect(text).toContain("Open JTalkSleepOn-demand subprocess");
            expect(text).toContain("Chibi-TTSSleepOn-demand subprocess");
        } finally {
            withPrewarm.unmount();
        }
    });
});
