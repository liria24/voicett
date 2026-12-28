import { HTTPError } from "vite-hub/server";
import { describe, expect, test } from "vitest";

import {
    MAX_FEATURE_FLAG_OVERRIDES,
    mapFeatureFlagUpstreamError,
    parseFeatureFlagKeyParam,
    parseFeatureFlagUpdateBody,
} from "../server/utils/flag-validation";
import { VoicettApiError } from "../server/utils/voicett-client";
import type { TelemetryResponse, TelemetryWindowSummary } from "../shared/types/voicett";
import { buildPrewarmSummary } from "../shared/utils/prewarm-summary";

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

function makeTelemetry(overrides?: Partial<TelemetryResponse>): TelemetryResponse {
    return {
        timestamp: "2026-12-28T00:00:00Z",
        runtime: {
            residency: {
                active_vcs: 1,
                tier: "warm",
                recent_vvms: 1,
                single_engine_active: false,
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
            parent_rss_mb: 24,
            voicevox_running: true,
            voicevox_rss_mb: 140,
            voicevox_loaded_slots: 1,
            ojt_running: false,
            ojt_rss_mb: 0,
        },
        current_window: makeWindow(),
        last_24h: makeWindow(),
        last_7d: makeWindow(),
        ...overrides,
    };
}

describe("feature flag validation", () => {
    test("normalizes valid flag keys and rejects malformed keys", () => {
        expect(parseFeatureFlagKeyParam("  Prewarm.Typing ")).toBe("prewarm.typing");
        expect(parseFeatureFlagKeyParam("feature_a-1")).toBe("feature_a-1");

        for (const bad of ["", "   ", "../secret", "bad key", ".leading", "trailing."]) {
            expect(() => parseFeatureFlagKeyParam(bad)).toThrow(HTTPError);
        }
    });

    test("accepts valid rollout payload with guild and user Snowflake overrides", () => {
        const parsed = parseFeatureFlagUpdateBody({
            enabled: true,
            rollout_percent: 25,
            rollout_scope: "USER",
            guild_overrides: {
                " 123456789012345678 ": true,
            },
            user_overrides: {
                "987654321098765432": false,
            },
        });

        expect(parsed).toEqual({
            enabled: true,
            rollout_percent: 25,
            rollout_scope: "user",
            guild_overrides: { "123456789012345678": true },
            user_overrides: { "987654321098765432": false },
        });
    });

    test("rejects invalid rollout_percent, scope, Snowflake IDs, and override limits", () => {
        expect(() =>
            parseFeatureFlagUpdateBody({
                enabled: "yes",
                rollout_percent: 10,
                rollout_scope: "guild",
            }),
        ).toThrow(HTTPError);

        for (const badPct of [-1, 101, 12.5, "50", Number.NaN]) {
            expect(() =>
                parseFeatureFlagUpdateBody({
                    enabled: true,
                    rollout_percent: badPct,
                    rollout_scope: "guild",
                }),
            ).toThrow(HTTPError);
        }

        expect(() =>
            parseFeatureFlagUpdateBody({
                enabled: true,
                rollout_percent: 10,
                rollout_scope: "channel",
            }),
        ).toThrow(HTTPError);

        expect(() =>
            parseFeatureFlagUpdateBody({
                enabled: true,
                rollout_percent: 10,
                rollout_scope: "guild",
                guild_overrides: { "12345": true },
            }),
        ).toThrow(HTTPError);

        expect(() =>
            parseFeatureFlagUpdateBody({
                enabled: true,
                rollout_percent: 10,
                rollout_scope: "guild",
                user_overrides: { "123456789012345678": "allow" },
            }),
        ).toThrow(HTTPError);

        const tooMany: Record<string, boolean> = {};
        for (let i = 0; i <= MAX_FEATURE_FLAG_OVERRIDES; i++) {
            tooMany[`100000000000000${String(i).padStart(3, "0")}`] = true;
        }
        expect(() =>
            parseFeatureFlagUpdateBody({
                enabled: true,
                rollout_percent: 0,
                rollout_scope: "guild",
                guild_overrides: tooMany,
            }),
        ).toThrow(HTTPError);
    });

    test("maps upstream VoicettApiError statuses to sanitized HTTP errors", () => {
        for (const [status, expectedCode] of [
            [400, "invalid_request"],
            [404, "not_found"],
            [503, "service_unavailable"],
        ] as const) {
            try {
                mapFeatureFlagUpstreamError(new VoicettApiError(status, "upstream", "raw detail"));
                expect.unreachable("should throw");
            } catch (err) {
                expect(err).toBeInstanceOf(HTTPError);
                const httpErr = err as HTTPError;
                expect(httpErr.status).toBe(status);
                expect((httpErr.data as { error?: string }).error).toBe(expectedCode);
            }
        }
    });
});

describe("buildPrewarmSummary", () => {
    test("merges flushed rollup with current live window without dropping active sources", () => {
        const telemetry = makeTelemetry({
            last_24h: makeWindow({
                prewarm: {
                    attempts: 10,
                    hits: 7,
                    hit_rate: 0.7,
                    skipped_guard: 2,
                    skipped_cooldown: 1,
                    errors: 0,
                    by_source: {
                        join_predict: {
                            attempts: 6,
                            hits: 5,
                            hit_rate: 0.833,
                            skipped_guard: 1,
                            skipped_cooldown: 0,
                            errors: 0,
                        },
                        typing: {
                            attempts: 4,
                            hits: 2,
                            hit_rate: 0.5,
                            skipped_guard: 1,
                            skipped_cooldown: 1,
                            errors: 0,
                        },
                    },
                },
            }),
            current_window: makeWindow({
                prewarm: {
                    attempts: 2,
                    hits: 1,
                    hit_rate: 0.5,
                    skipped_guard: 0,
                    skipped_cooldown: 1,
                    errors: 1,
                    by_source: {
                        join_predict: {
                            attempts: 1,
                            hits: 1,
                            hit_rate: 1,
                            skipped_guard: 0,
                            skipped_cooldown: 0,
                            errors: 0,
                        },
                        queue_next: {
                            attempts: 1,
                            hits: 0,
                            hit_rate: 0,
                            skipped_guard: 0,
                            skipped_cooldown: 1,
                            errors: 1,
                        },
                    },
                },
            }),
        });

        const merged = buildPrewarmSummary(telemetry, "24h");
        expect(merged).not.toBeNull();
        expect(merged?.attempts).toBe(12);
        expect(merged?.hits).toBe(8);
        expect(merged?.hitRate).toBeCloseTo(8 / 12, 5);
        expect(merged?.skippedGuard).toBe(2);
        expect(merged?.skippedCooldown).toBe(2);
        expect(merged?.errors).toBe(1);
        expect(merged?.rows.map((r) => r.source)).toEqual(["join_predict", "typing", "queue_next"]);
        expect(merged?.rows[0]).toMatchObject({
            source: "join_predict",
            attempts: 7,
            hits: 6,
            skippedGuard: 1,
        });
    });

    test("returns zero totalEvents when no prewarm telemetry is recorded", () => {
        const merged = buildPrewarmSummary(makeTelemetry(), "7d");
        expect(merged).not.toBeNull();
        expect(merged?.totalEvents).toBe(0);
        expect(merged?.rows).toEqual([]);
    });
});
