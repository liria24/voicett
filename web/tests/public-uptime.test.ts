import { beforeEach, describe, expect, test } from "bun:test";
import type { EnvRecord } from "../server/utils/env";
import {
    PUBLIC_UPTIME_FRESH_TTL_MS,
    PUBLIC_UPTIME_OUTAGE_TTL_MS,
    fetchPublicUptime,
    resetPublicUptimeCacheForTest,
} from "../server/utils/public-uptime";
import { type FetchLike, resetVoicettCacheForTest } from "../server/utils/voicett-client";

const sampleUptime = (window: "72h" | "30d" | "90d" = "72h") => ({
    timestamp: "2026-12-23T08:00:00Z",
    window,
    overall_pct: 99.95,
    has_data: true,
    tracked_since: "2026-12-20T00:00:00Z",
    total_downtime_minutes: 2,
    buckets: [
        {
            start_unix: 1798009200,
            end_unix: 1798012800,
            label: "2026-12-23T07:00:00Z",
            status: "operational" as const,
            uptime_pct: 100,
            online_minutes: 60,
            expected_minutes: 60,
            downtime_minutes: 0,
        },
    ],
    // Extra unexpected field that should never leak publicly
    internal_debug: "secret-should-be-stripped",
});

describe("Public uptime caching and outage resilience", () => {
    const env: EnvRecord = {
        VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
        VOICETT_OIDC: {
            getToken: async () => "mock-oidc-jwt",
        },
    };

    beforeEach(() => {
        resetPublicUptimeCacheForTest();
        resetVoicettCacheForTest();
    });

    test("caches operational responses for 60s and strips unexpected internal fields", async () => {
        let calls = 0;
        const mockFetch: FetchLike = async (input) => {
            calls++;
            const url = new URL(String(input));
            if (url.pathname === "/health") {
                return new Response(
                    JSON.stringify({ status: "ok", modules: { http: true, voicett: true } }),
                    { status: 200 },
                );
            }
            if (url.pathname === "/v1/admin/uptime") {
                return new Response(JSON.stringify(sampleUptime("72h")), { status: 200 });
            }
            return new Response("not found", { status: 404 });
        };

        const r1 = await fetchPublicUptime(env, "72h", { nowMs: 1_000_000, fetchImpl: mockFetch });
        expect(r1.status).toBe("operational");
        expect(r1.stale).toBe(false);
        expect(r1.uptime?.overall_pct).toBe(99.95);
        expect("internal_debug" in (r1.uptime as unknown as Record<string, unknown>)).toBe(false);
        expect(calls).toBe(2);

        // Cache hit within 60s TTL makes 0 upstream requests
        const r2 = await fetchPublicUptime(env, "72h", {
            nowMs: 1_000_000 + PUBLIC_UPTIME_FRESH_TTL_MS - 1_000,
            fetchImpl: mockFetch,
        });
        expect(r2.checked_at).toBe(r1.checked_at);
        expect(calls).toBe(2);

        // After 60s TTL, refreshes upstream
        const r3 = await fetchPublicUptime(env, "72h", {
            nowMs: 1_000_000 + PUBLIC_UPTIME_FRESH_TTL_MS + 1_000,
            fetchImpl: mockFetch,
        });
        expect(r3.checked_at).not.toBe(r1.checked_at);
        expect(calls).toBe(4);
    });

    test("coalesces concurrent requests for the same window into a single upstream fetch", async () => {
        let healthCalls = 0;
        let uptimeCalls = 0;
        const mockFetch: FetchLike = async (input) => {
            const url = new URL(String(input));
            if (url.pathname === "/health") {
                healthCalls++;
                return new Response(JSON.stringify({ status: "ok", modules: { voicett: true } }), {
                    status: 200,
                });
            }
            uptimeCalls++;
            return new Response(JSON.stringify(sampleUptime("30d")), { status: 200 });
        };

        const results = await Promise.all([
            fetchPublicUptime(env, "30d", { nowMs: 2_000_000, fetchImpl: mockFetch }),
            fetchPublicUptime(env, "30d", { nowMs: 2_000_000, fetchImpl: mockFetch }),
            fetchPublicUptime(env, "30d", { nowMs: 2_000_000, fetchImpl: mockFetch }),
        ]);

        expect(results).toHaveLength(3);
        expect(results.every((r) => r.status === "operational")).toBe(true);
        expect(healthCalls).toBe(1);
        expect(uptimeCalls).toBe(1);
    });

    test("reports degraded when Discord module is disconnected", async () => {
        const mockFetch: FetchLike = async (input) => {
            const url = new URL(String(input));
            if (url.pathname === "/health") {
                return new Response(
                    JSON.stringify({ status: "ok", modules: { http: true, voicett: false } }),
                    { status: 200 },
                );
            }
            return new Response(JSON.stringify(sampleUptime("72h")), { status: 200 });
        };

        const res = await fetchPublicUptime(env, "72h", { nowMs: 3_000_000, fetchImpl: mockFetch });
        expect(res.status).toBe("degraded");
        expect(res.stale).toBe(false);
    });

    test("serves last known uptime history with outage status when backend is unreachable", async () => {
        let down = false;
        let calls = 0;
        const mockFetch: FetchLike = async (input) => {
            calls++;
            if (down) {
                throw new Error("connection refused");
            }
            const url = new URL(String(input));
            if (url.pathname === "/health") {
                return new Response(JSON.stringify({ status: "ok", modules: { voicett: true } }), {
                    status: 200,
                });
            }
            return new Response(JSON.stringify(sampleUptime("72h")), { status: 200 });
        };

        // Prime last-known-good cache
        const okRes = await fetchPublicUptime(env, "72h", {
            nowMs: 4_000_000,
            fetchImpl: mockFetch,
        });
        expect(okRes.status).toBe("operational");

        // Backend goes down after TTL expires
        down = true;
        const outageRes = await fetchPublicUptime(env, "72h", {
            nowMs: 4_000_000 + PUBLIC_UPTIME_FRESH_TTL_MS + 1_000,
            fetchImpl: mockFetch,
        });
        expect(outageRes.status).toBe("outage");
        expect(outageRes.stale).toBe(true);
        expect(outageRes.uptime?.overall_pct).toBe(99.95);
        expect(outageRes.uptime?.buckets.length).toBe(1);

        // Outage response stays cached for 15s to protect recovering backend
        const callsAfterOutage = calls;
        await fetchPublicUptime(env, "72h", {
            nowMs: 4_000_000 + PUBLIC_UPTIME_FRESH_TTL_MS + 5_000,
            fetchImpl: mockFetch,
        });
        expect(calls).toBe(callsAfterOutage);

        // Recovers cleanly once outage cache TTL (15s) passes
        down = false;
        const recovered = await fetchPublicUptime(env, "72h", {
            nowMs: 4_000_000 + PUBLIC_UPTIME_FRESH_TTL_MS + PUBLIC_UPTIME_OUTAGE_TTL_MS + 2_000,
            fetchImpl: mockFetch,
        });
        expect(recovered.status).toBe("operational");
        expect(recovered.stale).toBe(false);
    });
});
