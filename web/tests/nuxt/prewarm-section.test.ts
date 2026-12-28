import { mountSuspended } from "@nuxt/test-utils/runtime";
import { describe, expect, test } from "vitest";
import { defineComponent, h } from "vue";
import type { AdminOverviewResponse, TelemetryWindowSummary } from "~~/shared/types/voicett";

import { AdminOverviewRuntimeSection, AdminUsagePrewarmSection } from "#components";

const USkeletonStub = defineComponent({
    name: "USkeleton",
    setup() {
        return () => h("div", { class: "skeleton" });
    },
});

const UEmptyStub = defineComponent({
    name: "UEmpty",
    props: {
        title: { type: String, default: undefined },
        description: { type: String, default: undefined },
    },
    setup(props) {
        return () => h("div", { class: "empty-state" }, [props.title, props.description]);
    },
});

const globalConfig = {
    stubs: {
        UEmpty: UEmptyStub,
        USkeleton: USkeletonStub,
    },
};

function makeWindow(overrides?: Partial<TelemetryWindowSummary>): TelemetryWindowSummary {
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

function makeOverview(
    prewarm24h?: TelemetryWindowSummary["prewarm"],
    prewarmCurrent?: TelemetryWindowSummary["prewarm"],
    prewarm7d?: TelemetryWindowSummary["prewarm"],
): AdminOverviewResponse {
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
            current_window: makeWindow({ prewarm: prewarmCurrent }),
            last_24h: makeWindow({ prewarm: prewarm24h }),
            last_7d: makeWindow({ prewarm: prewarm7d ?? prewarm24h }),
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
            manual_user_prefs: 14,
            auto_user_prefs: 6,
            user_pref_providers: { voicevox: 18, openjtalk: 2 },
            total_dict_entries: 40,
            dict_guilds: 5,
            popular_voices: [],
            audio_cache: {
                total_bytes: 1024 * 1024,
                window_bytes: 256 * 1024,
                main_bytes: 768 * 1024,
                total_entries: 12,
                window_entries: 3,
                main_entries: 9,
                max_entries: 500,
            },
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
            expect(withPrewarm.text()).toContain("2 / 4 slots · 256 MB cap · 80% prewarm hit");
        } finally {
            withPrewarm.unmount();
        }
    });
});
