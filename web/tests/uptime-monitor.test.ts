import { Database } from "bun:sqlite";
import { beforeEach, describe, expect, test } from "bun:test";
import type { EnvRecord } from "../server/utils/env";
import type { BootMode } from "../shared/types/voicett";
import type {
    D1DatabaseLike,
    D1PreparedStatementLike,
} from "../server/utils/d1";
import {
    classifyD1Bucket,
    planScheduledCronWarmups,
    probeBotHealth,
    pruneExpiredAuthRows,
    queryD1MonitorState,
    queryD1UptimeSnapshot,
    runUptimeCronCheck,
} from "../server/utils/uptime-monitor";
import type { FetchLike } from "../server/utils/voicett-client";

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

function toSqlParams(values: unknown[]): SqlParam[] {
    return values.map((v) => {
        if (
            v === null ||
            typeof v === "string" ||
            typeof v === "number" ||
            typeof v === "bigint" ||
            typeof v === "boolean" ||
            v instanceof Uint8Array
        ) {
            return v;
        }
        return null;
    });
}

function createSqliteD1(sqlite: Database): D1DatabaseLike & { batchCalls: number } {
    const stmtMeta = new WeakMap<D1PreparedStatementLike, { query: string; bound: SqlParam[] }>();
    const makeStmt = (query: string, bound: SqlParam[]): D1PreparedStatementLike => {
        const stmt: D1PreparedStatementLike = {
            bind(...values: unknown[]) {
                return makeStmt(query, toSqlParams(values));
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
                return {
                    success: true,
                    meta: { changes: Number(res.changes ?? 0) },
                };
            },
        };
        stmtMeta.set(stmt, { query, bound });
        return stmt;
    };

    const adapter: D1DatabaseLike & { batchCalls: number } = {
        batchCalls: 0,
        prepare(query: string) {
            return makeStmt(query, []);
        },
        async batch<T = Record<string, unknown>>(statements: D1PreparedStatementLike[]) {
            adapter.batchCalls++;
            const out: Array<{ results?: T[]; success?: boolean; meta?: { changes?: number } }> = [];
            for (const stmt of statements) {
                const meta = stmtMeta.get(stmt);
                if (!meta) {
                    throw new Error("unknown statement passed to batch");
                }
                const trimmed = meta.query.trimStart().toUpperCase();
                if (trimmed.startsWith("SELECT")) {
                    const results = sqlite.query(meta.query).all(...meta.bound) as T[];
                    out.push({ results, success: true });
                } else {
                    const res = sqlite.query(meta.query).run(...meta.bound);
                    out.push({ success: true, meta: { changes: Number(res.changes ?? 0) } });
                }
            }
            return out;
        },
    };

    return adapter;
}

function healthResponse(
    bootId: string,
    discordOk = true,
    opts?: { bootMode?: BootMode; draining?: boolean },
): Response {
    const payload: Record<string, unknown> = {
        status: "ok",
        boot_id: bootId,
        modules: { http: true, voicett: discordOk },
    };
    if (opts?.bootMode !== undefined) {
        payload.boot_mode = opts.bootMode;
    }
    if (opts?.draining !== undefined) {
        payload.draining = opts.draining;
    }
    return new Response(JSON.stringify(payload), {
        status: 200,
        headers: { "Content-Type": "application/json" },
    });
}

describe("Hybrid D1 uptime monitor (Cron + boot_id)", () => {
    let sqlite: Database;
    let db: D1DatabaseLike;
    let env: EnvRecord;
    const noSleep = async () => {};

    beforeEach(() => {
        sqlite = new Database(":memory:");
        sqlite.exec(SCHEMA_SQL);
        db = createSqliteD1(sqlite);
        env = {
            DB: db,
            VOICETT_API_BASE_URL: "https://api.voicett.liria.me",
        };
    });

    test("records initial operational minute and detects mid-minute restart via boot_id change", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);
        let currentBoot = "boot-alpha";
        const mockFetch: FetchLike = async () => healthResponse(currentBoot, true);

        // Minute 0: initial check (no previous boot_id -> operational, NOT a false restart)
        const r0 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs,
            nowFn: () => baseHourMs + 500,
            fetchImpl: mockFetch,
            sleepImpl: noSleep,
        });
        expect(r0.recorded).toBe(true);
        expect(r0.status).toBe("operational");
        expect(r0.reason).toBeNull();

        // Minute 1: same boot_id -> operational
        const r1 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 60_000,
            nowFn: () => baseHourMs + 60_500,
            fetchImpl: mockFetch,
            sleepImpl: noSleep,
        });
        expect(r1.status).toBe("operational");

        // Mid-minute deploy swap occurs at 10:01:20 -> 10:01:45 (new boot_id)
        currentBoot = "boot-beta";

        // Minute 2: HTTP is already 200 OK again, but boot_id changed -> degraded (restart)!
        const r2 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 120_000,
            nowFn: () => baseHourMs + 120_500,
            fetchImpl: mockFetch,
            sleepImpl: noSleep,
        });
        expect(r2.recorded).toBe(true);
        expect(r2.status).toBe("degraded");
        expect(r2.reason).toBe("restart");

        // Minute 3: stable on boot-beta -> operational
        const r3 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 180_000,
            nowFn: () => baseHourMs + 180_500,
            fetchImpl: mockFetch,
            sleepImpl: noSleep,
        });
        expect(r3.status).toBe("operational");

        // Snapshot never flickers across seconds :01, :30, :59 of the same minute
        const snapEarly = await queryD1UptimeSnapshot(db, "72h", baseHourMs + 181_000);
        const snapMid = await queryD1UptimeSnapshot(db, "72h", baseHourMs + 210_000);
        const snapLate = await queryD1UptimeSnapshot(db, "72h", baseHourMs + 239_000);

        for (const snap of [snapEarly, snapMid, snapLate]) {
            expect(snap.has_data).toBe(true);
            expect(snap.overall_pct).toBe(75); // 3/4 operational
            expect(snap.total_downtime_minutes).toBe(1);
            const curBar = snap.buckets[71]!;
            expect(curBar.status).toBe("degraded"); // strictly amber, never green!
            expect(curBar.expected_minutes).toBe(4);
            expect(curBar.online_minutes).toBe(3);
            expect(curBar.downtime_minutes).toBe(1);
            expect(curBar.degraded_minutes).toBe(1);
            expect(curBar.down_minutes).toBe(0);
            expect(curBar.restart_count).toBe(1);
        }
    });

    test("retries once after 5s on transient network blip and filters false positive when boot_id unchanged", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);
        const sleeps: number[] = [];
        let calls = 0;

        // Seed minute 0 healthy
        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs,
            nowFn: () => baseHourMs + 100,
            fetchImpl: async () => healthResponse("boot-stable"),
            sleepImpl: noSleep,
        });

        // Minute 1: attempt 1 throws transient error, retry 5s later succeeds with SAME boot_id
        const r1 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 60_000,
            nowFn: () => baseHourMs + 60_100,
            fetchImpl: async () => {
                calls++;
                if (calls === 1) {
                    throw new Error("temporary network reset");
                }
                return healthResponse("boot-stable");
            },
            sleepImpl: async (ms) => {
                sleeps.push(ms);
            },
        });

        expect(calls).toBe(2);
        expect(sleeps).toEqual([5_000]);
        expect(r1.retried).toBe(true);
        expect(r1.status).toBe("operational");
        expect(r1.reason).toBeNull();
    });

    test("retries once after 5s and catches restart if boot_id changed during retry window", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);

        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs,
            nowFn: () => baseHourMs + 100,
            fetchImpl: async () => healthResponse("boot-1"),
            sleepImpl: noSleep,
        });

        let calls = 0;
        const r1 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 60_000,
            nowFn: () => baseHourMs + 60_100,
            fetchImpl: async () => {
                calls++;
                if (calls === 1) {
                    return new Response("restarting", { status: 502 });
                }
                return healthResponse("boot-2");
            },
            sleepImpl: noSleep,
        });

        expect(calls).toBe(2);
        expect(r1.retried).toBe(true);
        expect(r1.status).toBe("degraded");
        expect(r1.reason).toBe("restart");
    });

    test("treats seamless handoff_resumed deploy as operational (100% uptime, green bar)", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);
        let currentBoot = "boot-alpha";
        let currentMode: BootMode = "cold";
        const mockFetch: FetchLike = async () =>
            healthResponse(currentBoot, true, { bootMode: currentMode, draining: false });

        // Minute 0: initial check
        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs,
            nowFn: () => baseHourMs + 200,
            fetchImpl: mockFetch,
            sleepImpl: noSleep,
        });

        // Seamless deploy handoff between Minute 0 and Minute 1
        currentBoot = "boot-beta";
        currentMode = "handoff_resumed";

        const r1 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 60_000,
            nowFn: () => baseHourMs + 60_200,
            fetchImpl: mockFetch,
            sleepImpl: noSleep,
        });
        expect(r1.recorded).toBe(true);
        expect(r1.status).toBe("operational");
        expect(r1.reason).toBe("handoff");

        // Minute 2: stable on boot-beta -> operational (reason null)
        const r2 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 120_000,
            nowFn: () => baseHourMs + 120_200,
            fetchImpl: mockFetch,
            sleepImpl: noSleep,
        });
        expect(r2.status).toBe("operational");
        expect(r2.reason).toBeNull();

        const snap = await queryD1UptimeSnapshot(db, "72h", baseHourMs + 125_000);
        expect(snap.overall_pct).toBe(100);
        expect(snap.total_downtime_minutes).toBe(0);
        const bar = snap.buckets[71]!;
        expect(bar.status).toBe("operational");
        expect(bar.restart_count).toBe(0);
        expect(bar.degraded_minutes).toBe(0);
        expect(bar.down_minutes).toBe(0);

        const state = await queryD1MonitorState(db);
        expect(state?.last_boot_id).toBe("boot-beta");
        expect(state?.last_status).toBe("operational");
    });

    test("marks handoff_fallback and cold restarts as degraded (restart)", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);

        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs,
            nowFn: () => baseHourMs + 100,
            fetchImpl: async () => healthResponse("boot-1", true, { bootMode: "cold" }),
            sleepImpl: noSleep,
        });

        // INVALID_SESSION / Attempt 3 leave+rejoin fallback -> degraded (restart)
        const r1 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 60_000,
            nowFn: () => baseHourMs + 60_100,
            fetchImpl: async () => healthResponse("boot-2", true, { bootMode: "handoff_fallback" }),
            sleepImpl: noSleep,
        });
        expect(r1.status).toBe("degraded");
        expect(r1.reason).toBe("restart");

        // Crash / OOM cold restart -> degraded (restart)
        const r2 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 120_000,
            nowFn: () => baseHourMs + 120_100,
            fetchImpl: async () => healthResponse("boot-3", true, { bootMode: "cold" }),
            sleepImpl: noSleep,
        });
        expect(r2.status).toBe("degraded");
        expect(r2.reason).toBe("restart");

        const snap = await queryD1UptimeSnapshot(db, "72h", baseHourMs + 125_000);
        const bar = snap.buckets[71]!;
        expect(bar.status).toBe("degraded");
        expect(bar.restart_count).toBe(2);
        expect(bar.degraded_minutes).toBe(2);
    });

    test("absorbs ~7-10s Volume deploy swap (2x 502) and startup RESUME window via bounded retries", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);

        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs,
            nowFn: () => baseHourMs + 100,
            fetchImpl: async () => healthResponse("boot-1", true, { bootMode: "cold" }),
            sleepImpl: noSleep,
        });

        // Minute 1: Volume swap returns 502 twice, then boot-2 responds handoff_resumed on attempt 3
        const swapSleeps: number[] = [];
        let swapCalls = 0;
        const rSwap = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 60_000,
            nowFn: () => baseHourMs + 60_100,
            fetchImpl: async () => {
                swapCalls++;
                if (swapCalls <= 2) {
                    return new Response("restarting", { status: 502 });
                }
                return healthResponse("boot-2", true, { bootMode: "handoff_resumed" });
            },
            sleepImpl: async (ms) => {
                swapSleeps.push(ms);
            },
        });
        expect(swapCalls).toBe(3);
        expect(swapSleeps).toEqual([5_000, 5_000]);
        expect(rSwap.retried).toBe(true);
        expect(rSwap.status).toBe("operational");
        expect(rSwap.reason).toBe("handoff");

        // Minute 2: New container boots with voicett=false, then handoff_pending, then handoff_resumed
        const startSleeps: number[] = [];
        let startCalls = 0;
        const rStart = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 120_000,
            nowFn: () => baseHourMs + 120_100,
            fetchImpl: async () => {
                startCalls++;
                if (startCalls === 1) {
                    return healthResponse("boot-3", false, { bootMode: "handoff_pending" });
                }
                if (startCalls === 2) {
                    return healthResponse("boot-3", true, { bootMode: "handoff_pending" });
                }
                return healthResponse("boot-3", true, { bootMode: "handoff_resumed" });
            },
            sleepImpl: async (ms) => {
                startSleeps.push(ms);
            },
        });
        expect(startCalls).toBe(3);
        expect(startSleeps).toEqual([2_000, 2_000]);
        expect(rStart.retried).toBe(true);
        expect(rStart.status).toBe("operational");
        expect(rStart.reason).toBe("handoff");

        const snap = await queryD1UptimeSnapshot(db, "72h", baseHourMs + 125_000);
        expect(snap.overall_pct).toBe(100);
        expect(snap.total_downtime_minutes).toBe(0);
    });

    test("handles active utterance drain immediately and retries cutover drain onto new container", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);

        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs,
            nowFn: () => baseHourMs + 100,
            fetchImpl: async () => healthResponse("boot-1", true, { bootMode: "cold", draining: false }),
            sleepImpl: noSleep,
        });

        // Minute 1: Old container actively draining an utterance (draining=true, voicett=true) -> 0 retries, operational
        let drainCalls = 0;
        const rDrain = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 60_000,
            nowFn: () => baseHourMs + 60_100,
            fetchImpl: async () => {
                drainCalls++;
                return healthResponse("boot-1", true, { bootMode: "cold", draining: true });
            },
            sleepImpl: noSleep,
        });
        expect(drainCalls).toBe(1);
        expect(rDrain.retried).toBe(false);
        expect(rDrain.status).toBe("operational");
        expect(rDrain.reason).toBeNull();

        // Minute 2: Full cutover chain: draining cutover -> 502 swap -> boot-2 voicett=false -> handoff_pending -> handoff_resumed
        const cutoverSleeps: number[] = [];
        let cutoverCalls = 0;
        const rCutover = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 120_000,
            nowFn: () => baseHourMs + 120_100,
            fetchImpl: async () => {
                cutoverCalls++;
                if (cutoverCalls === 1) {
                    return healthResponse("boot-1", false, { bootMode: "cold", draining: true });
                }
                if (cutoverCalls === 2) {
                    return new Response("swapping", { status: 502 });
                }
                if (cutoverCalls === 3) {
                    return healthResponse("boot-2", false, { bootMode: "handoff_pending", draining: false });
                }
                if (cutoverCalls === 4) {
                    return healthResponse("boot-2", true, { bootMode: "handoff_pending", draining: false });
                }
                return healthResponse("boot-2", true, { bootMode: "handoff_resumed", draining: false });
            },
            sleepImpl: async (ms) => {
                cutoverSleeps.push(ms);
            },
        });
        expect(cutoverCalls).toBe(5);
        expect(cutoverSleeps).toEqual([5_000, 5_000, 2_000, 2_000]);
        expect(rCutover.status).toBe("operational");
        expect(rCutover.reason).toBe("handoff");

        const snap = await queryD1UptimeSnapshot(db, "72h", baseHourMs + 125_000);
        expect(snap.overall_pct).toBe(100);
        expect(snap.total_downtime_minutes).toBe(0);
    });

    test("conservatively marks unresolved handoff_pending after fast retries as degraded (restart)", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);
        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs,
            nowFn: () => baseHourMs + 100,
            fetchImpl: async () => healthResponse("boot-1", true, { bootMode: "cold" }),
            sleepImpl: noSleep,
        });

        const sleeps: number[] = [];
        let calls = 0;
        const r = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 60_000,
            nowFn: () => baseHourMs + 60_100,
            fetchImpl: async () => {
                calls++;
                return healthResponse("boot-2", true, { bootMode: "handoff_pending" });
            },
            sleepImpl: async (ms) => {
                sleeps.push(ms);
            },
        });
        expect(calls).toBe(5);
        expect(sleeps).toEqual([2_000, 2_000, 2_000, 2_000]);
        expect(r.status).toBe("degraded");
        expect(r.reason).toBe("restart");
    });

    test("confirms discord_disconnected after bounded startup retries when Discord remains offline", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);
        const sleeps: number[] = [];
        let calls = 0;

        const r = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs,
            nowFn: () => baseHourMs + 100,
            fetchImpl: async () => {
                calls++;
                return healthResponse("boot-1", false, { bootMode: "cold", draining: false });
            },
            sleepImpl: async (ms) => {
                sleeps.push(ms);
            },
        });
        expect(calls).toBe(5);
        expect(sleeps).toEqual([2_000, 2_000, 2_000, 2_000]);
        expect(r.status).toBe("degraded");
        expect(r.reason).toBe("discord_disconnected");
    });

    test("confirms down after 3 failed attempts, preserves boot_id, and avoids double-penalizing recovery minute", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);

        // Minute 0: operational on boot-old
        await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs,
            nowFn: () => baseHourMs + 100,
            fetchImpl: async () => healthResponse("boot-old"),
            sleepImpl: noSleep,
        });

        // Minute 1: all 3 attempts fail -> confirmed down
        let failCalls = 0;
        const failSleeps: number[] = [];
        const r1 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 60_000,
            nowFn: () => baseHourMs + 65_100,
            fetchImpl: async () => {
                failCalls++;
                throw new Error("connection refused");
            },
            sleepImpl: async (ms) => {
                failSleeps.push(ms);
            },
        });
        expect(failCalls).toBe(3);
        expect(failSleeps).toEqual([5_000, 5_000]);
        expect(r1.status).toBe("down");
        expect(r1.reason).toBe("unreachable");

        // boot_id is preserved across outage
        const stateDown = await queryD1MonitorState(db);
        expect(stateDown?.last_status).toBe("down");
        expect(stateDown?.last_boot_id).toBe("boot-old");

        // Minute 2: bot comes back up on boot-new -> operational (outage already counted on minute 1!)
        const r2 = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 120_000,
            nowFn: () => baseHourMs + 120_100,
            fetchImpl: async () => healthResponse("boot-new"),
            sleepImpl: noSleep,
        });
        expect(r2.status).toBe("operational");
        expect(r2.reason).toBeNull();

        const stateRecovered = await queryD1MonitorState(db);
        expect(stateRecovered?.last_status).toBe("operational");
        expect(stateRecovered?.last_boot_id).toBe("boot-new");

        // Hourly bar is strictly red ("down") with exactly 1m downtime
        const snap = await queryD1UptimeSnapshot(db, "72h", baseHourMs + 125_000);
        const bar = snap.buckets[71]!;
        expect(bar.status).toBe("down");
        expect(bar.downtime_minutes).toBe(1);
        expect(bar.down_minutes).toBe(1);
        expect(bar.degraded_minutes).toBe(0);
    });

    test("ignores duplicate cron invocations for the same minute (no double counting)", async () => {
        const baseHourMs = Date.UTC(2026, 11, 23, 10, 0, 0);

        const first = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 15_000, // 10:00:15 -> minute 10:00
            nowFn: () => baseHourMs + 15_100,
            fetchImpl: async () => healthResponse("boot-1"),
            sleepImpl: noSleep,
        });
        expect(first.recorded).toBe(true);

        const dup = await runUptimeCronCheck(env, {
            scheduledTimeMs: baseHourMs + 42_000, // 10:00:42 -> same minute 10:00
            nowFn: () => baseHourMs + 42_100,
            fetchImpl: async () => new Response("error", { status: 503 }),
            sleepImpl: noSleep,
        });
        expect(dup.recorded).toBe(false);
        expect(dup.skipped).toBe("duplicate_minute");

        const snap = await queryD1UptimeSnapshot(db, "72h", baseHourMs + 50_000);
        const bar = snap.buckets[71]!;
        expect(bar.expected_minutes).toBe(1);
        expect(bar.online_minutes).toBe(1);
        expect(bar.status).toBe("operational");
    });

    test("never rounds non-100% availability up to 100.00% and enforces strict bar colors", () => {
        // 1m degraded out of 1440m day (99.93%) -> amber, NOT green
        const d1 = classifyD1Bucket(1440, 1439, 1, 0, true);
        expect(d1.status).toBe("degraded");
        expect(d1.uptimePct).toBe(99.93);
        expect(d1.downtimeMinutes).toBe(1);

        // 1m down out of 129,600m (99.9992%) -> capped at 99.99, NEVER 100.00!
        const d2 = classifyD1Bucket(129600, 129599, 0, 1, true);
        expect(d2.status).toBe("degraded");
        expect(d2.uptimePct).toBe(99.99);

        // 20m confirmed outage in a day (98.61% < 99.0%) -> red ("down")
        const d3 = classifyD1Bucket(1440, 1420, 0, 20, true);
        expect(d3.status).toBe("down");
        expect(d3.uptimePct).toBe(98.61);

        // 1m confirmed outage in an hour -> red ("down")
        const h1 = classifyD1Bucket(60, 59, 0, 1, false);
        expect(h1.status).toBe("down");
        expect(h1.uptimePct).toBe(98.33);

        // 0m interruption -> green ("operational") at 100%
        const h0 = classifyD1Bucket(60, 60, 0, 0, false);
        expect(h0.status).toBe("operational");
        expect(h0.uptimePct).toBe(100);
    });

    test("prunes expired minute and hourly rows on hour/day boundaries", async () => {
        const dayBoundaryMs = Date.UTC(2026, 11, 23, 0, 0, 0);
        const dayBoundarySec = Math.floor(dayBoundaryMs / 1000);

        // Seed stale minute (100h old) and stale hourly row (100d old)
        await db
            .prepare(
                `INSERT INTO uptime_minutes (minute_unix, status, reason, boot_id, latency_ms, checked_at)
                 VALUES (?, 'operational', NULL, 'old', 10, ?)`,
            )
            .bind(dayBoundarySec - 100 * 3600, dayBoundarySec - 100 * 3600)
            .run();
        await db
            .prepare(
                `INSERT INTO uptime_hourly (hour_unix, total_minutes, operational_minutes, degraded_minutes, down_minutes, restart_count, first_minute_unix)
                 VALUES (?, 60, 60, 0, 0, 0, ?)`,
            )
            .bind(dayBoundarySec - 100 * 86400, dayBoundarySec - 100 * 86400)
            .run();

        await runUptimeCronCheck(env, {
            scheduledTimeMs: dayBoundaryMs,
            nowFn: () => dayBoundaryMs + 100,
            fetchImpl: async () => healthResponse("boot-fresh"),
            sleepImpl: noSleep,
        });

        const minCount = await db
            .prepare(`SELECT COUNT(*) AS c FROM uptime_minutes`)
            .first<{ c: number }>();
        const hourCount = await db
            .prepare(`SELECT COUNT(*) AS c FROM uptime_hourly`)
            .first<{ c: number }>();
        expect(minCount?.c).toBe(1);
        expect(hourCount?.c).toBe(1);
    });

    test("prunes expired millisecond-epoch Better Auth rows while keeping active rows", async () => {
        sqlite.exec(`
            CREATE TABLE session (id TEXT PRIMARY KEY, expires_at INTEGER NOT NULL);
            CREATE TABLE verification (id TEXT PRIMARY KEY, expires_at INTEGER NOT NULL);
            CREATE TABLE oauth_access_token (id TEXT PRIMARY KEY, expires_at INTEGER);
            CREATE TABLE oauth_refresh_token (id TEXT PRIMARY KEY, expires_at INTEGER);
            CREATE TABLE oauth_client_assertion (id TEXT PRIMARY KEY, expires_at INTEGER NOT NULL);
            CREATE TABLE rate_limit (id TEXT PRIMARY KEY, last_request INTEGER NOT NULL);
        `);

        const nowMs = Date.UTC(2026, 11, 23, 0, 0, 0);
        sqlite.query(`INSERT INTO session VALUES ('old', ?), ('fresh', ?)`).run(nowMs - 1_000, nowMs + 60_000);
        sqlite
            .query(`INSERT INTO verification VALUES ('old', ?), ('fresh', ?)`)
            .run(nowMs - 5_000, nowMs + 60_000);
        sqlite
            .query(`INSERT INTO oauth_access_token VALUES ('old', ?), ('fresh', ?), ('null', NULL)`)
            .run(nowMs - 1, nowMs + 60_000);
        sqlite
            .query(`INSERT INTO oauth_refresh_token VALUES ('old', ?), ('fresh', ?)`)
            .run(nowMs - 1, nowMs + 60_000);
        sqlite
            .query(`INSERT INTO oauth_client_assertion VALUES ('old', ?), ('fresh', ?)`)
            .run(nowMs - 1, nowMs + 60_000);
        sqlite
            .query(`INSERT INTO rate_limit VALUES ('old', ?), ('fresh', ?)`)
            .run(nowMs - 8 * 86_400_000, nowMs - 60_000);

        await pruneExpiredAuthRows(db, nowMs);

        expect((sqlite.query(`SELECT COUNT(*) AS c FROM session`).get() as { c: number }).c).toBe(1);
        expect((sqlite.query(`SELECT COUNT(*) AS c FROM verification`).get() as { c: number }).c).toBe(1);
        expect((sqlite.query(`SELECT COUNT(*) AS c FROM oauth_access_token`).get() as { c: number }).c).toBe(2);
        expect((sqlite.query(`SELECT COUNT(*) AS c FROM oauth_refresh_token`).get() as { c: number }).c).toBe(1);
        expect((sqlite.query(`SELECT COUNT(*) AS c FROM oauth_client_assertion`).get() as { c: number }).c).toBe(1);
        expect((sqlite.query(`SELECT COUNT(*) AS c FROM rate_limit`).get() as { c: number }).c).toBe(1);
    });

    test("WP-H02: enforces total wall-clock elapsed budget (HTTP attempts + sleeps <= 20s) in probeBotHealth", async () => {
        let clockMs = 1_000_000;
        let attempts = 0;
        const sleeps: number[] = [];

        // Each HTTP attempt hangs 5s before failing; worst-case must stay <= 20s wall clock.
        const outcome = await probeBotHealth("https://api.voicett.liria.me", {
            nowFn: () => clockMs,
            fetchImpl: async () => {
                attempts++;
                clockMs += 5_000;
                throw new Error("timeout");
            },
            sleepImpl: async (ms) => {
                sleeps.push(ms);
                clockMs += ms;
            },
        });

        const totalElapsedMs = clockMs - 1_000_000;
        expect(outcome.kind).toBe("down");
        expect(totalElapsedMs).toBeLessThanOrEqual(20_000);
        expect(attempts).toBe(2);
        expect(sleeps).toEqual([5_000]);
    });

    test("WP-H02: staggers Cron warmups off :00 / :05 and skips warmups when down or over budget", () => {
        // 00:00 UTC (daily pruning boundary) must NOT run SC or package warmups
        const atMidnight = planScheduledCronWarmups({
            scheduledTimeMs: Date.UTC(2026, 11, 24, 0, 0, 0),
            elapsedMs: 1_000,
            uptimeResult: { recorded: true, status: "operational" },
        });
        expect(atMidnight.runSourceControlWarmup).toBe(false);
        expect(atMidnight.runPackageAuditWarmup).toBe(false);

        // :03 runs Source Control warmup only
        const atMin03 = planScheduledCronWarmups({
            scheduledTimeMs: Date.UTC(2026, 11, 24, 0, 3, 0),
            elapsedMs: 1_000,
            uptimeResult: { recorded: true, status: "operational" },
        });
        expect(atMin03.runSourceControlWarmup).toBe(true);
        expect(atMin03.runPackageAuditWarmup).toBe(false);

        // 06:07 runs Package Audit warmup only (off :05 5m Go poll)
        const atMin07 = planScheduledCronWarmups({
            scheduledTimeMs: Date.UTC(2026, 11, 24, 6, 7, 0),
            elapsedMs: 1_000,
            uptimeResult: { recorded: true, status: "operational" },
        });
        expect(atMin07.runSourceControlWarmup).toBe(false);
        expect(atMin07.runPackageAuditWarmup).toBe(true);

        // Skips warmups when bot is down
        const whileDown = planScheduledCronWarmups({
            scheduledTimeMs: Date.UTC(2026, 11, 24, 0, 3, 0),
            elapsedMs: 1_000,
            uptimeResult: { recorded: true, status: "down" },
        });
        expect(whileDown.runSourceControlWarmup).toBe(false);
        expect(whileDown.skippedReason).toBe("bot_down");

        // Skips warmups when probe consumed high wall-clock budget
        const overBudget = planScheduledCronWarmups({
            scheduledTimeMs: Date.UTC(2026, 11, 24, 0, 3, 0),
            elapsedMs: 19_000,
            uptimeResult: { recorded: true, status: "degraded" },
        });
        expect(overBudget.runSourceControlWarmup).toBe(false);
        expect(overBudget.skippedReason).toBe("budget_exceeded");
    });
});
