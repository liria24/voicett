import { describe, expect, test } from "bun:test";
import type { EnvRecord } from "../src/server/env";
import {
    VoicettApiError,
    acquireVoicettAuthToken,
    fetchVoicettFeedback,
    fetchVoicettOverviewEnvelope,
    fetchVoicettTimeSeries,
    normalizeFeedbackFilter,
    normalizeTimeRange,
    normalizeUptimeWindow,
    updateVoicettFeedbackStatus,
} from "../src/server/voicett-client";
import type { FetchLike } from "../src/server/voicett-client";

describe("voicett OIDC client", () => {
    test("acquires token from VOICETT_OIDC binding", async () => {
        const env: EnvRecord = {
            VOICETT_OIDC: {
                getToken: async () => "es256.jwt.token",
            },
        };
        expect(await acquireVoicettAuthToken(env)).toBe("es256.jwt.token");
    });

    test("supports object return shape { token } from OIDC binding", async () => {
        const env: EnvRecord = {
            VOICETT_OIDC: {
                getToken: async () => ({ token: "obj.jwt.token" }),
            },
        };
        expect(await acquireVoicettAuthToken(env)).toBe("obj.jwt.token");
    });

    test("refuses DEV_LOCAL_BEARER_TOKEN fallback in production", async () => {
        const env: EnvRecord = {
            NODE_ENV: "production",
            DEV_LOCAL_BEARER_TOKEN: "dev-only-token",
        };
        await expect(acquireVoicettAuthToken(env)).rejects.toBeInstanceOf(VoicettApiError);
    });

    test("allows DEV_LOCAL_BEARER_TOKEN only in development", async () => {
        const env: EnvRecord = {
            NODE_ENV: "development",
            DEV_LOCAL_BEARER_TOKEN: "dev-only-token",
        };
        expect(await acquireVoicettAuthToken(env)).toBe("dev-only-token");
    });

    test("degrades gracefully when overview fails but health responds", async () => {
        const mockFetch: FetchLike = async (input) => {
            const url = String(input);
            if (url.endsWith("/health")) {
                return new Response(JSON.stringify({ status: "ok", modules: { voicett: true } }), {
                    status: 200,
                });
            }
            return new Response("unauthorized", { status: 401 });
        };

        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: {
                getToken: async () => "bad-token",
            },
        };

        const res = await fetchVoicettOverviewEnvelope(env, mockFetch);
        expect(res.online).toBe(true);
        expect(res.overview).toBeNull();
        expect(res.health?.status).toBe("ok");
        expect(res.error).toContain("401");
    });

    test("normalizes time ranges, uptime windows, and feedback filters safely", () => {
        expect(normalizeTimeRange("7d")).toBe("7d");
        expect(normalizeTimeRange("30d")).toBe("30d");
        expect(normalizeTimeRange("invalid")).toBe("24h");
        expect(normalizeTimeRange(undefined)).toBe("24h");

        expect(normalizeUptimeWindow("30d")).toBe("30d");
        expect(normalizeUptimeWindow("90d")).toBe("90d");
        expect(normalizeUptimeWindow("unknown")).toBe("72h");

        expect(normalizeFeedbackFilter("open")).toBe("open");
        expect(normalizeFeedbackFilter("resolved")).toBe("resolved");
        expect(normalizeFeedbackFilter("anything")).toBe("all");
    });

    test("skips redundant /health probe on overview happy path and reuses shared OIDC token", async () => {
        let tokenMints = 0;
        const requestedPaths: string[] = [];
        const mockFetch: FetchLike = async (input, init) => {
            const url = new URL(String(input));
            requestedPaths.push(`${init?.method ?? "GET"} ${url.pathname}${url.search}`);
            if (url.pathname === "/v1/admin/overview") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-23T00:00:00Z",
                        started_at: "2026-12-23T00:00:00Z",
                        uptime_seconds: 100,
                        discord_connected: true,
                        total_guilds: 1,
                        active_guilds_24h: 1,
                        active_guilds_7d: 1,
                        chibi_loaded: false,
                        audio_cache_max_bytes: 1000,
                        telemetry: {},
                        active_sessions: [],
                        store: {},
                    }),
                    { status: 200 },
                );
            }
            if (url.pathname === "/v1/admin/timeseries") {
                return new Response(
                    JSON.stringify({ timestamp: "2026-12-23T00:00:00Z", range: "24h", buckets: [] }),
                    { status: 200 },
                );
            }
            if (url.pathname === "/v1/admin/feedback") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-23T00:00:00Z",
                        status: "open",
                        counts: { open: 1, resolved: 0, total: 1 },
                        items: [],
                    }),
                    { status: 200 },
                );
            }
            if (url.pathname === "/v1/admin/feedback/7" && init?.method === "PATCH") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-23T00:00:00Z",
                        item: { id: 7, status: "resolved" },
                        counts: { open: 0, resolved: 1, total: 1 },
                    }),
                    { status: 200 },
                );
            }
            return new Response("not found", { status: 404 });
        };

        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: {
                getToken: async () => {
                    tokenMints++;
                    return "shared-jwt";
                },
            },
        };

        const token = await acquireVoicettAuthToken(env);
        const [ov, ts, fb, upd] = await Promise.all([
            fetchVoicettOverviewEnvelope(env, { fetchImpl: mockFetch, token }),
            fetchVoicettTimeSeries(env, "24h", { fetchImpl: mockFetch, token }),
            fetchVoicettFeedback(env, "open", 50, { fetchImpl: mockFetch, token }),
            updateVoicettFeedbackStatus(env, 7, "resolved", { fetchImpl: mockFetch, token }),
        ]);

        expect(tokenMints).toBe(1);
        expect(ov.online).toBe(true);
        expect(requestedPaths.some((p) => p.includes("/health"))).toBe(false);
        expect(ts.range).toBe("24h");
        expect(fb.counts.open).toBe(1);
        expect(upd.item.status).toBe("resolved");
    });
});
