import { beforeEach, describe, expect, test } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import type { FetchLike } from "../server/utils/http-client";
import {
    VoicettApiError,
    acquireVoicettAuthToken,
    createVoicettBan,
    createVoicettChangelog,
    deleteVoicettBan,
    deleteVoicettChangelog,
    deleteVoicettFeedback,
    fetchVoicettBans,
    fetchVoicettChangelog,
    fetchVoicettFeedback,
    fetchVoicettOverviewEnvelope,
    fetchVoicettPresence,
    fetchVoicettTimeSeries,
    normalizeBotActivityType,
    normalizeBotOnlineStatus,
    normalizeChangelogCategory,
    normalizeChangelogFilter,
    normalizeChangelogStatus,
    normalizeFeedbackFilter,
    normalizeTimeRange,
    normalizeUptimeWindow,
    resetVoicettCacheForTest,
    resetVoicettPresence,
    updateVoicettChangelog,
    updateVoicettFeedbackStatus,
    updateVoicettPresence,
    upsertVoicettChangelogBySlug,
} from "../server/utils/voicett-client";

function makeJwt(expUnixSec: number, sub = "worker"): string {
    const encode = (obj: object) =>
        btoa(JSON.stringify(obj)).replaceAll("+", "-").replaceAll("/", "_").replaceAll(/=+$/g, "");
    return `${encode({ alg: "ES256", typ: "JWT" })}.${encode({ sub, exp: expUnixSec })}.sig`;
}

describe("voicett OIDC client", () => {
    beforeEach(() => {
        resetVoicettCacheForTest();
    });

    test("acquires token from VOICETT_OIDC binding", async () => {
        const env: EnvRecord = {
            VOICETT_OIDC: {
                getToken: async () => "es256.jwt.token",
            },
        };
        expect(await acquireVoicettAuthToken(env)).toBe("es256.jwt.token");
    });

    test("caches JWT until 60s before exp and refreshes after expiry", async () => {
        let mints = 0;
        const env: EnvRecord = {
            OIDC_AUDIENCE: "https://voicett-api.internal",
            VOICETT_OIDC: {
                getToken: async () => {
                    mints++;
                    return makeJwt(2000 + mints * 1000);
                },
            },
        };

        const t1 = await acquireVoicettAuthToken(env, { nowMs: 1_000_000 });
        const t2 = await acquireVoicettAuthToken(env, { nowMs: 2_500_000 });
        expect(t1).toBe(t2);
        expect(mints).toBe(1);

        // Within 60s expiry buffer (exp = 3000s -> buffer at 2940s)
        const t3 = await acquireVoicettAuthToken(env, { nowMs: 2_950_000 });
        expect(t3).not.toBe(t1);
        expect(mints).toBe(2);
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

    test("degrades gracefully when overview returns HTTP 401 and health responds", async () => {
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

    test("skips redundant /health probe when upstream is already unreachable", async () => {
        const requestedPaths: string[] = [];
        const mockFetch: FetchLike = async (input) => {
            requestedPaths.push(new URL(String(input)).pathname);
            throw new Error("network timeout");
        };

        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: {
                getToken: async () => "valid-token",
            },
        };

        const res = await fetchVoicettOverviewEnvelope(env, mockFetch);
        expect(res.online).toBe(false);
        expect(requestedPaths).toEqual(["/v1/admin/overview"]);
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

    test("reuses short-TTL read cache, bypasses on refresh, and invalidates feedback on PATCH", async () => {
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
                    JSON.stringify({
                        timestamp: "2026-12-23T00:00:00Z",
                        range: "24h",
                        buckets: [],
                    }),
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
        const [ov, ts, fb] = await Promise.all([
            fetchVoicettOverviewEnvelope(env, { fetchImpl: mockFetch, token }),
            fetchVoicettTimeSeries(env, "24h", { fetchImpl: mockFetch, token }),
            fetchVoicettFeedback(env, "open", 50, { fetchImpl: mockFetch, token }),
        ]);

        // Second cached call does not hit upstream
        await fetchVoicettTimeSeries(env, "24h", { fetchImpl: mockFetch, token });
        expect(requestedPaths.filter((p) => p.includes("/timeseries")).length).toBe(1);

        // refresh: true bypasses short-TTL read cache
        await fetchVoicettTimeSeries(env, "24h", { fetchImpl: mockFetch, token, refresh: true });
        expect(requestedPaths.filter((p) => p.includes("/timeseries")).length).toBe(2);

        // PATCH invalidates cached feedback reads
        const upd = await updateVoicettFeedbackStatus(env, 7, "resolved", {
            fetchImpl: mockFetch,
            token,
        });
        await fetchVoicettFeedback(env, "open", 50, { fetchImpl: mockFetch, token });
        expect(requestedPaths.filter((p) => p.startsWith("GET /v1/admin/feedback")).length).toBe(2);

        expect(tokenMints).toBe(1);
        expect(ov.online).toBe(true);
        expect(requestedPaths.some((p) => p.includes("/health"))).toBe(false);
        expect(ts.range).toBe("24h");
        expect(fb.counts.open).toBe(1);
        expect(upd.item.status).toBe("resolved");
    });

    test("revalidates with If-None-Match on refresh and reuses cached JSON on 304 Not Modified", async () => {
        const seenIfNoneMatch: Array<string | null> = [];
        const mockFetch: FetchLike = async (_input, init) => {
            const inm = new Headers(init?.headers).get("if-none-match");
            seenIfNoneMatch.push(inm);
            if (inm === 'W/"ts-v1"') {
                return new Response(null, {
                    status: 304,
                    headers: { ETag: 'W/"ts-v1"' },
                });
            }
            return new Response(
                JSON.stringify({
                    timestamp: "2026-12-23T00:00:00Z",
                    range: "7d",
                    buckets: [],
                }),
                { status: 200, headers: { ETag: 'W/"ts-v1"' } },
            );
        };

        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: {
                getToken: async () => "shared-jwt",
            },
        };

        const first = await fetchVoicettTimeSeries(env, "7d", {
            fetchImpl: mockFetch,
            token: "shared-jwt",
        });
        const refreshed = await fetchVoicettTimeSeries(env, "7d", {
            fetchImpl: mockFetch,
            token: "shared-jwt",
            refresh: true,
        });

        expect(first.range).toBe("7d");
        expect(refreshed).toEqual(first);
        expect(seenIfNoneMatch).toEqual([null, 'W/"ts-v1"']);
    });

    test("negative-caches failed overview envelope briefly and bypasses negative cache on refresh", async () => {
        let calls = 0;
        const mockFetch: FetchLike = async () => {
            calls++;
            throw new Error("upstream unreachable");
        };

        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: {
                getToken: async () => "shared-jwt",
            },
        };

        const first = await fetchVoicettOverviewEnvelope(env, {
            fetchImpl: mockFetch,
            token: "shared-jwt",
        });
        const second = await fetchVoicettOverviewEnvelope(env, {
            fetchImpl: mockFetch,
            token: "shared-jwt",
        });
        const forced = await fetchVoicettOverviewEnvelope(env, {
            fetchImpl: mockFetch,
            token: "shared-jwt",
            refresh: true,
        });

        expect(first.online).toBe(false);
        expect(second.online).toBe(false);
        expect(forced.online).toBe(false);
        expect(calls).toBe(2);
    });

    test("keeps abort timeout active through res.json() body read and cancels unread 304 / error bodies", async () => {
        let canceled304 = 0;
        let canceledError = 0;
        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: {
                getToken: async () => "shared-jwt",
            },
        };

        // 1. Non-2xx and 304 bodies are canceled cleanly.
        let tsCalls = 0;
        const cancelMockFetch: FetchLike = async (_input, init) => {
            tsCalls++;
            const inm = new Headers(init?.headers).get("if-none-match");
            if (tsCalls === 1) {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-23T00:00:00Z",
                        range: "24h",
                        buckets: [],
                    }),
                    { status: 200, headers: { ETag: 'W/"v1"' } },
                );
            }
            if (inm === 'W/"v1"') {
                const body304 = new ReadableStream<Uint8Array>({
                    cancel() {
                        canceled304++;
                    },
                });
                return {
                    status: 304,
                    ok: false,
                    headers: new Headers({ ETag: 'W/"v1"' }),
                    body: body304,
                } as unknown as Response;
            }
            const errBody = new ReadableStream<Uint8Array>({
                start(controller) {
                    controller.enqueue(new TextEncoder().encode("internal error body"));
                },
                cancel() {
                    canceledError++;
                },
            });
            return new Response(errBody, { status: 500 });
        };

        await fetchVoicettTimeSeries(env, "24h", {
            fetchImpl: cancelMockFetch,
            token: "shared-jwt",
        });
        await fetchVoicettTimeSeries(env, "24h", {
            fetchImpl: cancelMockFetch,
            token: "shared-jwt",
            refresh: true,
        });
        expect(canceled304).toBe(1);

        await expect(
            fetchVoicettTimeSeries(env, "7d", { fetchImpl: cancelMockFetch, token: "shared-jwt" }),
        ).rejects.toBeInstanceOf(VoicettApiError);
        expect(canceledError).toBe(1);

        // 2. Abort signal stays active while reading slow response body (res.json()).
        let signalAbortedDuringBody = false;
        const hangingBodyFetch: FetchLike = async (_input, init) => {
            const signal = init?.signal;
            const res = new Response("{}", { status: 200 });
            Object.defineProperty(res, "json", {
                value: () =>
                    new Promise((_resolve, reject) => {
                        signal?.addEventListener("abort", () => {
                            signalAbortedDuringBody = true;
                            reject(new DOMException("Aborted", "AbortError"));
                        });
                    }),
            });
            return res;
        };

        const { fetchVoicettHealth } = await import("../server/utils/voicett-client");
        await expect(fetchVoicettHealth(env, hangingBodyFetch, 30)).rejects.toMatchObject({
            status: 502,
            code: "upstream_unreachable",
        });
        expect(signalAbortedDuringBody).toBe(true);

        // 3. Overview envelope sanitizes internal network error strings.
        const leakFetch: FetchLike = async () => {
            throw new Error("connect ECONNREFUSED 10.0.0.42:8080 internal-secret");
        };
        const ov = await fetchVoicettOverviewEnvelope(env, {
            fetchImpl: leakFetch,
            token: "shared-jwt",
            refresh: true,
        });
        expect(ov.online).toBe(false);
        expect(ov.error).toBe("Bot API is currently unreachable.");
        expect(ov.error).not.toContain("10.0.0.42");
    });

    test("normalizes changelog filters/enums and invalidates changelog cache on mutations", async () => {
        expect(normalizeChangelogFilter("draft")).toBe("draft");
        expect(normalizeChangelogFilter("published")).toBe("published");
        expect(normalizeChangelogFilter("archived")).toBe("archived");
        expect(normalizeChangelogFilter("invalid")).toBe("all");
        expect(normalizeChangelogCategory("fix")).toBe("fix");
        expect(normalizeChangelogCategory("bad")).toBeNull();
        expect(normalizeChangelogStatus("published")).toBe("published");
        expect(normalizeChangelogStatus("unknown")).toBeNull();

        const requests: string[] = [];
        const mockFetch: FetchLike = async (input, init) => {
            const url = new URL(String(input));
            const method = init?.method ?? "GET";
            requests.push(`${method} ${url.pathname}${url.search}`);
            if (method === "GET" && url.pathname === "/v1/admin/changelog") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-25T00:00:00Z",
                        status: "all",
                        counts: { draft: 1, published: 0, archived: 0, total: 1 },
                        items: [],
                    }),
                    { status: 200 },
                );
            }
            if (method === "DELETE" && url.pathname === "/v1/admin/changelog/1") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-25T00:00:00Z",
                        deleted_id: 1,
                        counts: { draft: 0, published: 0, archived: 0, total: 0 },
                    }),
                    { status: 200 },
                );
            }
            return new Response(
                JSON.stringify({
                    timestamp: "2026-12-25T00:00:00Z",
                    item: { id: 1, slug: "2026-12-note", status: "draft" },
                    counts: { draft: 1, published: 0, archived: 0, total: 1 },
                }),
                { status: 200 },
            );
        };

        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: { getToken: async () => "jwt" },
        };

        await fetchVoicettChangelog(env, "all", 50, { fetchImpl: mockFetch, token: "jwt" });
        await fetchVoicettChangelog(env, "all", 50, { fetchImpl: mockFetch, token: "jwt" });
        expect(requests.filter((r) => r.startsWith("GET ")).length).toBe(1);

        await createVoicettChangelog(
            env,
            {
                version: "v1.0.0",
                categories: ["feature"],
                title_ja: "新機能",
                body_ja: "概要と詳細",
            },
            { fetchImpl: mockFetch, token: "jwt" },
        );
        await fetchVoicettChangelog(env, "all", 50, { fetchImpl: mockFetch, token: "jwt" });
        expect(requests.filter((r) => r.startsWith("GET ")).length).toBe(2);

        await upsertVoicettChangelogBySlug(
            env,
            "v1.0.0",
            { categories: ["improvement"], title_ja: "改善", body_ja: "概要と詳細" },
            { fetchImpl: mockFetch, token: "jwt" },
        );
        await updateVoicettChangelog(
            env,
            1,
            { status: "published" },
            { fetchImpl: mockFetch, token: "jwt" },
        );
        await deleteVoicettChangelog(env, 1, { fetchImpl: mockFetch, token: "jwt" });

        expect(requests).toContain("POST /v1/admin/changelog");
        expect(requests).toContain("PUT /v1/admin/changelog/slug/v1.0.0");
        expect(requests).toContain("PATCH /v1/admin/changelog/1");
        expect(requests).toContain("DELETE /v1/admin/changelog/1");
    });

    test("normalizes presence enums and invalidates presence + overview caches on PUT/DELETE", async () => {
        expect(normalizeBotOnlineStatus("DND")).toBe("dnd");
        expect(normalizeBotOnlineStatus("invisible")).toBe("invisible");
        expect(normalizeBotOnlineStatus("offline")).toBeNull();
        expect(normalizeBotActivityType("Listening")).toBe("listening");
        expect(normalizeBotActivityType("none")).toBe("none");
        expect(normalizeBotActivityType("streaming")).toBeNull();

        const requests: string[] = [];
        let presenceRev = 0;
        let overviewRev = 0;
        const mockFetch: FetchLike = async (input, init) => {
            const url = new URL(String(input));
            const method = init?.method ?? "GET";
            requests.push(`${method} ${url.pathname}`);
            if (method === "GET" && url.pathname === "/v1/admin/presence") {
                presenceRev++;
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-26T00:00:00Z",
                        presence: {
                            status: "online",
                            activity_type: "custom",
                            activity_text: `rev-${presenceRev}`,
                        },
                        default_presence: {
                            status: "online",
                            activity_type: "custom",
                            activity_text: "Let me in with /join",
                        },
                        is_default: presenceRev === 1,
                        discord_connected: true,
                        applied_live: true,
                        pending_sync: false,
                    }),
                    { status: 200 },
                );
            }
            if (method === "GET" && url.pathname === "/v1/admin/overview") {
                overviewRev++;
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-26T00:00:00Z",
                        started_at: "2026-12-26T00:00:00Z",
                        uptime_seconds: overviewRev,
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
            return new Response(
                JSON.stringify({
                    timestamp: "2026-12-26T00:00:00Z",
                    presence: {
                        status: method === "DELETE" ? "online" : "idle",
                        activity_type: method === "DELETE" ? "custom" : "playing",
                        activity_text: method === "DELETE" ? "Let me in with /join" : "VOICEVOX",
                    },
                    default_presence: {
                        status: "online",
                        activity_type: "custom",
                        activity_text: "Let me in with /join",
                    },
                    is_default: method === "DELETE",
                    discord_connected: true,
                    applied_live: true,
                    pending_sync: false,
                }),
                { status: 200 },
            );
        };

        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: { getToken: async () => "jwt" },
        };

        await fetchVoicettPresence(env, { fetchImpl: mockFetch, token: "jwt" });
        await fetchVoicettPresence(env, { fetchImpl: mockFetch, token: "jwt" });
        await fetchVoicettOverviewEnvelope(env, { fetchImpl: mockFetch, token: "jwt" });
        expect(requests.filter((r) => r === "GET /v1/admin/presence").length).toBe(1);
        expect(requests.filter((r) => r === "GET /v1/admin/overview").length).toBe(1);

        await updateVoicettPresence(
            env,
            { status: "idle", activity_type: "playing", activity_text: "VOICEVOX" },
            { fetchImpl: mockFetch, token: "jwt" },
        );
        await fetchVoicettPresence(env, { fetchImpl: mockFetch, token: "jwt" });
        await fetchVoicettOverviewEnvelope(env, { fetchImpl: mockFetch, token: "jwt" });
        expect(requests.filter((r) => r === "GET /v1/admin/presence").length).toBe(2);
        expect(requests.filter((r) => r === "GET /v1/admin/overview").length).toBe(2);

        await resetVoicettPresence(env, { fetchImpl: mockFetch, token: "jwt" });
        await fetchVoicettPresence(env, { fetchImpl: mockFetch, token: "jwt" });
        expect(requests).toContain("PUT /v1/admin/presence");
        expect(requests).toContain("DELETE /v1/admin/presence");
        expect(requests.filter((r) => r === "GET /v1/admin/presence").length).toBe(3);
    });

    test("deletes feedback and manages moderation bans while invalidating caches", async () => {
        const calls: Array<{ method: string; path: string; body?: string }> = [];
        const mockFetch: FetchLike = async (input, init) => {
            const url = new URL(String(input));
            const method = init?.method ?? "GET";
            calls.push({
                method,
                path: `${url.pathname}${url.search}`,
                body: typeof init?.body === "string" ? init.body : undefined,
            });
            if (method === "DELETE" && url.pathname === "/v1/admin/feedback/42") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-30T00:00:00Z",
                        deleted: true,
                        id: 42,
                        counts: { open: 0, resolved: 0, total: 0 },
                    }),
                    { status: 200 },
                );
            }
            if (method === "GET" && url.pathname === "/v1/admin/bans") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-30T00:00:00Z",
                        target_type: "discord_user",
                        include_expired: true,
                        total: 1,
                        items: [
                            {
                                id: 7,
                                target_type: "discord_user",
                                subject_key: "du_0123456789abcdef",
                                scope: "feedback",
                                created_at: "2026-12-30T00:00:00Z",
                                expired: false,
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }
            if (method === "POST" && url.pathname === "/v1/admin/bans") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-30T00:00:00Z",
                        item: {
                            id: 7,
                            target_type: "discord_user",
                            subject_key: "du_0123456789abcdef",
                            scope: "feedback",
                            created_at: "2026-12-30T00:00:00Z",
                            expired: false,
                        },
                        disconnected_sessions: 1,
                    }),
                    { status: 201 },
                );
            }
            if (method === "DELETE" && url.pathname === "/v1/admin/bans/7") {
                return new Response(
                    JSON.stringify({
                        timestamp: "2026-12-30T00:00:00Z",
                        deleted: true,
                        id: 7,
                    }),
                    { status: 200 },
                );
            }
            return new Response("not found", { status: 404 });
        };

        const env: EnvRecord = {
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
            VOICETT_OIDC: { getToken: async () => "jwt" },
        };

        const delFb = await deleteVoicettFeedback(env, 42, { fetchImpl: mockFetch, token: "jwt" });
        expect(delFb.deleted).toBe(true);

        const created = await createVoicettBan(
            env,
            {
                target_type: "discord_user",
                subject_key: "du_0123456789abcdef",
                scope: "feedback",
            },
            { fetchImpl: mockFetch, token: "jwt" },
        );
        expect(created.disconnected_sessions).toBe(1);

        const listed = await fetchVoicettBans(env, "discord_user", true, {
            fetchImpl: mockFetch,
            token: "jwt",
        });
        expect(listed.items).toHaveLength(1);

        const removed = await deleteVoicettBan(env, 7, { fetchImpl: mockFetch, token: "jwt" });
        expect(removed.deleted).toBe(true);

        expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual([
            "DELETE /v1/admin/feedback/42",
            "POST /v1/admin/bans",
            "GET /v1/admin/bans?target_type=discord_user&include_expired=1",
            "DELETE /v1/admin/bans/7",
        ]);
    });
});
