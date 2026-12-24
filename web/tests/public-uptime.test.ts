import { Database } from "bun:sqlite";
import { beforeEach, describe, expect, test } from "bun:test";
import type { EnvRecord } from "../server/utils/env";
import {
    MONITOR_STATE_MAX_AGE_SECONDS,
    PUBLIC_UPTIME_FRESH_TTL_MS,
    PUBLIC_UPTIME_OUTAGE_TTL_MS,
    fetchPublicUptime,
    isCacheableUptimeHtmlResponse,
    isCacheableUptimeHtmlUrl,
    resetPublicUptimeCacheForTest,
} from "../server/utils/public-uptime";
import type {
    D1DatabaseLike,
    D1PreparedStatementLike,
} from "../server/utils/d1";
import { runUptimeCronCheck } from "../server/utils/uptime-monitor";
import { type FetchLike, resetVoicettCacheForTest } from "../server/utils/voicett-client";

const SCHEMA_SQL = `
CREATE TABLE uptime_minutes (
    minute_unix INTEGER PRIMARY KEY,
    status TEXT NOT NULL,
    reason TEXT,
    boot_id TEXT,
    latency_ms INTEGER,
    checked_at INTEGER NOT NULL
);
CREATE TABLE uptime_hourly (
    hour_unix INTEGER PRIMARY KEY,
    total_minutes INTEGER NOT NULL,
    operational_minutes INTEGER NOT NULL,
    degraded_minutes INTEGER NOT NULL,
    down_minutes INTEGER NOT NULL,
    restart_count INTEGER DEFAULT 0 NOT NULL,
    first_minute_unix INTEGER NOT NULL
);
CREATE TABLE uptime_monitor_state (
    id INTEGER PRIMARY KEY,
    last_minute_unix INTEGER NOT NULL,
    last_status TEXT NOT NULL,
    last_reason TEXT,
    last_boot_id TEXT,
    last_checked_at INTEGER NOT NULL,
    last_latency_ms INTEGER
);
`;

type SqlParam = string | number | bigint | boolean | Uint8Array | null;

function createSqliteD1(sqlite: Database): D1DatabaseLike {
    const makeStmt = (query: string, bound: SqlParam[]): D1PreparedStatementLike => ({
        bind(...values: unknown[]) {
            return makeStmt(
                query,
                values.map((v) =>
                    v === null ||
                    typeof v === "string" ||
                    typeof v === "number" ||
                    typeof v === "bigint" ||
                    typeof v === "boolean" ||
                    v instanceof Uint8Array
                        ? v
                        : null,
                ),
            );
        },
        async first<T = Record<string, unknown>>() {
            const row = sqlite.query(query).get(...bound) as T | null | undefined;
            return row ?? null;
        },
        async all<T = Record<string, unknown>>() {
            const results = sqlite.query(query).all(...bound) as T[];
            return { results };
        },
        async run() {
            const res = sqlite.query(query).run(...bound);
            return { success: true, meta: { changes: Number(res.changes ?? 0) } };
        },
    });

    return { prepare: (query: string) => makeStmt(query, []) };
}

describe("Public uptime backed by D1 monitor", () => {
    let sqlite: Database;
    let db: D1DatabaseLike;
    let env: EnvRecord;
    const noSleep = async () => {};

    beforeEach(() => {
        resetPublicUptimeCacheForTest();
        resetVoicettCacheForTest();
        sqlite = new Database(":memory:");
        sqlite.exec(SCHEMA_SQL);
        db = createSqliteD1(sqlite);
        env = {
            DB: db,
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
        };
    });

    test("reads finalized D1 history with zero Railway HTTP requests while monitor state is fresh", async () => {
        const baseMs = Date.UTC(2026, 11, 23, 10, 0, 0);
        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseMs,
            nowFn: () => baseMs + 200,
            fetchImpl: async () =>
                new Response(
                    JSON.stringify({
                        status: "ok",
                        boot_id: "boot-1",
                        modules: { http: true, voicett: true },
                    }),
                    { status: 200 },
                ),
            sleepImpl: noSleep,
        });

        let railwayCalls = 0;
        const guardFetch: FetchLike = async () => {
            railwayCalls++;
            throw new Error("should not call Railway when D1 monitor state is fresh");
        };

        const r1 = await fetchPublicUptime(env, "72h", {
            nowMs: baseMs + 10_000,
            fetchImpl: guardFetch,
        });
        expect(r1.status).toBe("operational");
        expect(r1.stale).toBe(false);
        expect(r1.uptime?.has_data).toBe(true);
        expect(r1.uptime?.overall_pct).toBe(100);
        expect(railwayCalls).toBe(0);

        // Cache hit within 60s TTL returns identical snapshot
        const r2 = await fetchPublicUptime(env, "72h", {
            nowMs: baseMs + 10_000 + PUBLIC_UPTIME_FRESH_TTL_MS - 1_000,
            fetchImpl: guardFetch,
        });
        expect(r2.checked_at).toBe(r1.checked_at);
        expect(railwayCalls).toBe(0);
    });

    test("keeps public status operational at 100% across a seamless handoff_resumed deploy", async () => {
        const baseMs = Date.UTC(2026, 11, 23, 10, 0, 0);
        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseMs,
            nowFn: () => baseMs + 100,
            fetchImpl: async () =>
                new Response(
                    JSON.stringify({
                        status: "ok",
                        boot_id: "boot-1",
                        boot_mode: "cold",
                        draining: false,
                        modules: { http: true, voicett: true },
                    }),
                    { status: 200 },
                ),
            sleepImpl: noSleep,
        });
        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseMs + 60_000,
            nowFn: () => baseMs + 60_100,
            fetchImpl: async () =>
                new Response(
                    JSON.stringify({
                        status: "ok",
                        boot_id: "boot-2",
                        boot_mode: "handoff_resumed",
                        draining: false,
                        modules: { http: true, voicett: true },
                    }),
                    { status: 200 },
                ),
            sleepImpl: noSleep,
        });

        const pub = await fetchPublicUptime(env, "72h", {
            nowMs: baseMs + 70_000,
        });
        expect(pub.status).toBe("operational");
        expect(pub.stale).toBe(false);
        expect(pub.uptime?.overall_pct).toBe(100);
        expect(pub.uptime?.total_downtime_minutes).toBe(0);
        expect(pub.uptime?.buckets[71]?.status).toBe("operational");
        expect(pub.uptime?.buckets[71]?.restart_count).toBe(0);
    });

    test("reports live outage directly from D1 without stale warning and caches for 15s", async () => {
        const baseMs = Date.UTC(2026, 11, 23, 10, 0, 0);
        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseMs,
            nowFn: () => baseMs + 200,
            fetchImpl: async () => {
                throw new Error("connection refused");
            },
            sleepImpl: noSleep,
        });

        let railwayCalls = 0;
        const guardFetch: FetchLike = async () => {
            railwayCalls++;
            throw new Error("should not call Railway directly");
        };

        const r1 = await fetchPublicUptime(env, "72h", {
            nowMs: baseMs + 15_000,
            fetchImpl: guardFetch,
        });
        expect(r1.status).toBe("outage");
        expect(r1.stale).toBe(false);
        expect(r1.uptime?.total_downtime_minutes).toBe(1);
        expect(r1.uptime?.buckets[71]?.status).toBe("down");
        expect(railwayCalls).toBe(0);

        // Outage response stays cached for 15s
        const r2 = await fetchPublicUptime(env, "72h", {
            nowMs: baseMs + 15_000 + PUBLIC_UPTIME_OUTAGE_TTL_MS - 1_000,
            fetchImpl: guardFetch,
        });
        expect(r2.checked_at).toBe(r1.checked_at);
    });

    test("falls back to live /health probe only when D1 state is empty or stale (>5m)", async () => {
        const baseMs = Date.UTC(2026, 11, 23, 10, 0, 0);
        let healthCalls = 0;
        const mockFetch: FetchLike = async () => {
            healthCalls++;
            return new Response(
                JSON.stringify({ status: "ok", modules: { http: true, voicett: false } }),
                { status: 200 },
            );
        };

        // Empty DB -> probes /health once and serves subsequent hits from resolved-value cache
        const first = await fetchPublicUptime(env, "30d", { nowMs: baseMs, fetchImpl: mockFetch });
        const second = await fetchPublicUptime(env, "30d", {
            nowMs: baseMs + 5_000,
            fetchImpl: mockFetch,
        });
        expect(healthCalls).toBe(1);
        expect(first.status).toBe("degraded");
        expect(first.stale).toBe(false);
        expect(second.checked_at).toBe(first.checked_at);

        // Seed an old monitor row (>5m old) -> triggers fallback and marks stale: true
        resetPublicUptimeCacheForTest();
        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseMs,
            nowFn: () => baseMs,
            fetchImpl: async () =>
                new Response(
                    JSON.stringify({
                        status: "ok",
                        boot_id: "boot-old",
                        modules: { http: true, voicett: true },
                    }),
                    { status: 200 },
                ),
            sleepImpl: noSleep,
        });

        const staleMs = baseMs + (MONITOR_STATE_MAX_AGE_SECONDS + 30) * 1000;
        const staleRes = await fetchPublicUptime(env, "72h", {
            nowMs: staleMs,
            fetchImpl: mockFetch,
        });
        expect(healthCalls).toBe(2);
        expect(staleRes.status).toBe("degraded");
        expect(staleRes.stale).toBe(true);
    });

    test("WB-L02: treats handoff_pending and draining cutovers as operational in fallback probe", async () => {
        const baseMs = Date.UTC(2026, 11, 23, 12, 0, 0);

        const pendingRes = await fetchPublicUptime(env, "72h", {
            nowMs: baseMs,
            fetchImpl: async () =>
                new Response(
                    JSON.stringify({
                        status: "ok",
                        boot_mode: "handoff_pending",
                        draining: false,
                        modules: { http: true, voicett: false },
                    }),
                    { status: 200 },
                ),
        });
        expect(pendingRes.status).toBe("operational");

        resetPublicUptimeCacheForTest();
        resetVoicettCacheForTest();
        const drainingRes = await fetchPublicUptime(env, "72h", {
            nowMs: baseMs,
            fetchImpl: async () =>
                new Response(
                    JSON.stringify({
                        status: "ok",
                        boot_mode: "cold",
                        draining: true,
                        modules: { http: true, voicett: false },
                    }),
                    { status: 200 },
                ),
        });
        expect(drainingRes.status).toBe("operational");

        resetPublicUptimeCacheForTest();
        resetVoicettCacheForTest();
        const resumedDisconnectedRes = await fetchPublicUptime(env, "72h", {
            nowMs: baseMs,
            fetchImpl: async () =>
                new Response(
                    JSON.stringify({
                        status: "ok",
                        boot_mode: "handoff_resumed",
                        draining: false,
                        modules: { http: true, voicett: false },
                    }),
                    { status: 200 },
                ),
        });
        expect(resumedDisconnectedRes.status).toBe("degraded");
    });

    test("WB-M06 & WP-M01: checks uptime HTML cacheability without URL allocation and rejects private/no-store", () => {
        expect(isCacheableUptimeHtmlUrl("https://voicett.liria.me/uptime")).toBe(true);
        expect(isCacheableUptimeHtmlUrl("https://voicett.liria.me/uptime/")).toBe(true);
        expect(isCacheableUptimeHtmlUrl("/uptime")).toBe(true);
        expect(isCacheableUptimeHtmlUrl("https://voicett.liria.me/uptime?window=30d")).toBe(false);
        expect(isCacheableUptimeHtmlUrl("https://voicett.liria.me/admin/security")).toBe(false);

        expect(
            isCacheableUptimeHtmlResponse(
                new Response("<html>ok</html>", {
                    status: 200,
                    headers: {
                        "content-type": "text/html; charset=utf-8",
                        "cache-control": "public, max-age=30, s-maxage=60",
                    },
                }),
            ),
        ).toBe(true);
        expect(
            isCacheableUptimeHtmlResponse(
                new Response("<html>private</html>", {
                    status: 200,
                    headers: {
                        "content-type": "text/html; charset=utf-8",
                        "cache-control": "private, max-age=60",
                    },
                }),
            ),
        ).toBe(false);
        expect(
            isCacheableUptimeHtmlResponse(
                new Response("<html>no-store</html>", {
                    status: 200,
                    headers: {
                        "content-type": "text/html; charset=utf-8",
                        "cache-control": "no-store",
                    },
                }),
            ),
        ).toBe(false);
        expect(
            isCacheableUptimeHtmlResponse(
                new Response("<html>cookie</html>", {
                    status: 200,
                    headers: {
                        "content-type": "text/html; charset=utf-8",
                        "set-cookie": "sid=abc",
                    },
                }),
            ),
        ).toBe(false);
    });

    test("WP-M04: prevents D1 recomputation stampede during SWR window across concurrent requests", async () => {
        const baseMs = Date.UTC(2026, 11, 23, 14, 0, 0);
        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseMs,
            nowFn: () => baseMs,
            fetchImpl: async () =>
                new Response(
                    JSON.stringify({ status: "ok", boot_id: "b1", modules: { voicett: true } }),
                    { status: 200 },
                ),
            sleepImpl: noSleep,
        });

        // Seed a stale Edge Cache entry (70s old -> past 60s fresh TTL, within 300s SWR)
        const stalePayload = {
            status: "operational" as const,
            checked_at: new Date(baseMs).toISOString(),
            window: "72h" as const,
            uptime: null,
            stale: false,
        };
        let edgePutCount = 0;
        const fakeEdgeCache = {
            async match() {
                return new Response(JSON.stringify(stalePayload), {
                    status: 200,
                    headers: { "Content-Type": "application/json" },
                });
            },
            async put() {
                edgePutCount++;
                return undefined;
            },
        } as unknown as Cache;

        let d1PrepareCount = 0;
        const countedDb: D1DatabaseLike = {
            prepare(query: string) {
                d1PrepareCount++;
                return db.prepare(query);
            },
        };
        const bgTasks: Promise<unknown>[] = [];
        const swrNowMs = baseMs + 70_000;

        // 5 truly concurrent requests inside SWR window should trigger only ONE background D1 recompute
        const responses = await Promise.all(
            Array.from({ length: 5 }, (_, i) =>
                fetchPublicUptime({ ...env, DB: countedDb }, "72h", {
                    nowMs: swrNowMs + i * 50,
                    edgeCache: fakeEdgeCache,
                    waitUntil: (p) => {
                        bgTasks.push(p);
                    },
                }),
            ),
        );
        for (const res of responses) {
            expect(res.status).toBe("operational");
        }
        await Promise.all(bgTasks);

        // One computeFreshPublicUptime issues 3 D1 statements (earliest, hourly, monitor_state) + 1 edge put
        expect(d1PrepareCount).toBe(3);
        expect(edgePutCount).toBe(1);
    });
});
