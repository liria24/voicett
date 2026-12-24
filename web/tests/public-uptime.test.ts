import { Database } from "bun:sqlite";
import { beforeEach, describe, expect, test } from "bun:test";
import type { EnvRecord } from "../server/utils/env";
import {
    MONITOR_STATE_MAX_AGE_SECONDS,
    PUBLIC_UPTIME_FRESH_TTL_MS,
    PUBLIC_UPTIME_OUTAGE_TTL_MS,
    fetchPublicUptime,
    resetPublicUptimeCacheForTest,
} from "../server/utils/public-uptime";
import {
    type D1DatabaseLike,
    type D1PreparedStatementLike,
    runUptimeCronCheck,
} from "../server/utils/uptime-monitor";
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
});
