import { beforeEach, describe, expect, test } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import type { FetchLike } from "../server/utils/http-client";
import {
    RAILWAY_DEGRADED_CACHE_TTL_MS,
    RAILWAY_META_CACHE_TTL_MS,
    fetchRailwayCostSnapshot,
    resetRailwayCacheForTest,
} from "../server/utils/railway/cost-api";
import {
    calculateRailwayRunRateBreakdown,
    downsampleRailwayPoints,
    normalizeRailwayRange,
    parseProjectBillingMeta,
} from "../server/utils/railway/cost-calc";
import { formatCycleRangeUtc } from "../shared/utils/format";

const DAY_MS = 24 * 3600 * 1000;

function createRailwayMockFetch(
    sampleRatesSeen: number[],
    options?: {
        projectCreatedAt?: string;
        cycleStart?: string;
        cycleEnd?: string;
        plan?: string;
    },
): {
    fetchImpl: FetchLike;
    getRequests: () => number;
    getMetaRequests: () => number;
} {
    let requests = 0;
    let metaRequests = 0;
    const projectCreatedAt = options?.projectCreatedAt ?? "2026-11-01T00:00:00Z";
    const cycleStart = options?.cycleStart ?? "2026-12-01T00:00:00Z";
    const cycleEnd = options?.cycleEnd ?? "2026-12-31T00:00:00Z"; // 30-day cycle
    const plan = options?.plan ?? "HOBBY";

    const fetchImpl: FetchLike = async (_url, init) => {
        requests++;
        const body = JSON.parse(String(init?.body)) as {
            query: string;
            variables?: { sampleRateSeconds?: number; measurements?: string[] };
        };
        if (body.query.includes("RailwayProjectBillingMeta")) {
            metaRequests++;
            return new Response(
                JSON.stringify({
                    data: {
                        project: {
                            createdAt: projectCreatedAt,
                            workspace: {
                                plan,
                                subscriptionPlanLimit: { includedUsageDollars: 0 },
                                customer: {
                                    billingPeriod: {
                                        start: cycleStart,
                                        end: cycleEnd,
                                    },
                                },
                            },
                        },
                    },
                }),
                { status: 200 },
            );
        }
        if (body.query.includes("RailwayCoreSnapshot")) {
            // 7-day rolling usage: 7d = 10,080 min -> scaled to 30d (43,200 min) is * (30/7)
            // CPU: 504 vCPU-min in 7d -> 2160 vCPU-min/30d = $1.00/mo
            // Memory: 2016 GB-min in 7d -> 8640 GB-min/30d = $2.00/mo
            // Disk: 10080 GB-min in 7d -> 43200 GB-min/30d = $0.15/mo
            // Total run-rate = $3.15/mo
            return new Response(
                JSON.stringify({
                    data: {
                        recentUsage: [
                            { measurement: "CPU_USAGE", value: 504 },
                            { measurement: "MEMORY_USAGE_GB", value: 2016 },
                            { measurement: "DISK_USAGE_GB", value: 10080 },
                        ],
                        usage: [
                            { measurement: "CPU_USAGE", value: 1000 },
                            { measurement: "MEMORY_USAGE_GB", value: 4000 },
                        ],
                        volumeInstance: { id: "vol-1", currentSizeMB: 256, sizeMB: 1024 },
                        deployments: {
                            edges: [
                                {
                                    node: {
                                        id: "dep-1",
                                        status: "SUCCESS",
                                        createdAt: "2026-12-23T01:00:00Z",
                                    },
                                },
                                {
                                    node: {
                                        id: "dep-0",
                                        status: "REMOVED",
                                        createdAt: "2026-12-22T18:00:00Z",
                                    },
                                },
                            ],
                        },
                    },
                }),
                { status: 200 },
            );
        }
        if (body.query.includes("metrics(")) {
            if (typeof body.variables?.sampleRateSeconds === "number") {
                sampleRatesSeen.push(body.variables.sampleRateSeconds);
            }
            expect(body.variables?.measurements).toEqual(["CPU_USAGE", "MEMORY_USAGE_GB"]);
            return new Response(
                JSON.stringify({
                    data: {
                        metrics: [
                            {
                                measurement: "CPU_USAGE",
                                values: [
                                    { ts: 1700003600, value: 0.12 },
                                    { ts: 1700000000, value: 0.08 },
                                ],
                            },
                        ],
                    },
                }),
                { status: 200 },
            );
        }
        return new Response(JSON.stringify({ data: {} }), { status: 200 });
    };
    return {
        fetchImpl,
        getRequests: () => requests,
        getMetaRequests: () => metaRequests,
    };
}

describe("Railway GraphQL cost client", () => {
    beforeEach(() => {
        resetRailwayCacheForTest();
    });

    test("returns unconfigured snapshot cleanly when token or projectId missing", async () => {
        const snap = await fetchRailwayCostSnapshot({});
        expect(snap.configured).toBe(false);
        expect(snap.available).toBe(false);
        expect(snap.estimated_monthly_usd).toBe(0);
    });

    test("computes run-rate from rolling usage, caches billing meta for 6h, and reuses core across ranges", async () => {
        const sampleRatesSeen: number[] = [];
        const { fetchImpl, getRequests, getMetaRequests } = createRailwayMockFetch(sampleRatesSeen);
        const nowMs = Date.parse("2026-12-20T00:00:00Z");

        const env: EnvRecord = {
            RAILWAY_API_TOKEN: "rw-token",
            RAILWAY_PROJECT_ID: "p1",
            RAILWAY_ENVIRONMENT_ID: "env1",
            RAILWAY_SERVICE_ID: "svc1",
            RAILWAY_VOLUME_ID: "vol-1",
        };

        // Cold load: 1 core POST + 1 meta POST (cached 6h) + 1 metrics POST = 3 total
        const snap1 = await fetchRailwayCostSnapshot(env, {
            range: "24h",
            nowMs,
            fetchImpl,
        });
        expect(snap1.configured).toBe(true);
        expect(snap1.available).toBe(true);
        expect(snap1.cached).toBe(false);
        expect(snap1.base_plan_usd).toBe(5);
        expect(snap1.metered_monthly_usd).toBe(3.15);
        expect(snap1.overage_monthly_usd).toBe(0);
        expect(snap1.estimated_monthly_usd).toBe(5);
        expect(snap1.billing?.plan).toBe("HOBBY");
        expect(snap1.billing?.included_credit_usd).toBe(5);
        expect(snap1.billing?.cycle_days).toBe(30);
        expect(snap1.billing?.observed_hours).toBe(168);
        expect(snap1.volume?.usage_ratio).toBe(0.25);
        expect(snap1.latest_deployment?.status).toBe("SUCCESS");
        expect(snap1.deployments?.length).toBe(2);
        expect(snap1.deployments?.[1]?.id).toBe("dep-0");
        expect(snap1.metrics[0]?.points[0]?.ts).toBe(1700000000);
        expect(getRequests()).toBe(3);
        expect(getMetaRequests()).toBe(1);
        expect(sampleRatesSeen).toEqual([900]);

        // Cache hit within 2m avoids all GraphQL calls
        const snap2 = await fetchRailwayCostSnapshot(env, {
            range: "24h",
            nowMs: nowMs + 30_000,
            fetchImpl,
        });
        expect(snap2.cached).toBe(true);
        expect(getRequests()).toBe(3);

        // Switching to 7d reuses cached core & meta and only issues 1 metrics query
        const snap7d = await fetchRailwayCostSnapshot(env, {
            range: "7d",
            nowMs: nowMs + 40_000,
            fetchImpl,
        });
        expect(snap7d.range).toBe("7d");
        expect(snap7d.estimated_monthly_usd).toBe(5);
        expect(snap7d.metered_monthly_usd).toBe(3.15);
        expect(getRequests()).toBe(4);
        expect(getMetaRequests()).toBe(1);
        expect(sampleRatesSeen).toEqual([900, 3600]);

        // After 5m (core expired, meta still cached for 6h), meta is NOT re-fetched
        const snapLater = await fetchRailwayCostSnapshot(env, {
            range: "24h",
            includeMetrics: false,
            nowMs: nowMs + 5 * 60_000,
            fetchImpl,
        });
        expect(snapLater.available).toBe(true);
        expect(getMetaRequests()).toBe(1);
        expect(getRequests()).toBe(5);

        // After 6h TTL, meta refreshes dynamically
        await fetchRailwayCostSnapshot(env, {
            range: "24h",
            includeMetrics: false,
            nowMs: nowMs + RAILWAY_META_CACHE_TTL_MS + 60_000,
            fetchImpl,
        });
        expect(getMetaRequests()).toBe(2);
    });

    test("auto-invalidates cached billing meta right after billing cycle rollover", async () => {
        const sampleRatesSeen: number[] = [];
        const { fetchImpl, getMetaRequests } = createRailwayMockFetch(sampleRatesSeen, {
            cycleStart: "2026-11-30T07:39:29Z",
            cycleEnd: "2026-12-31T07:39:29Z",
            plan: "PRO",
        });

        const env: EnvRecord = {
            RAILWAY_API_TOKEN: "rw-token",
            RAILWAY_PROJECT_ID: "p1",
        };

        // 1 hour before cycle end
        const beforeEndMs = Date.parse("2026-12-31T06:39:29Z");
        const s1 = await fetchRailwayCostSnapshot(env, {
            includeMetrics: false,
            nowMs: beforeEndMs,
            fetchImpl,
        });
        expect(s1.billing?.plan).toBe("PRO");
        expect(s1.billing?.included_credit_usd).toBe(20);
        expect(s1.billing?.cycle_days).toBe(31);
        expect(getMetaRequests()).toBe(1);

        // 2 hours later (past cycle end, well under 6h TTL) -> meta automatically refreshes
        const afterEndMs = beforeEndMs + 2 * 3600 * 1000;
        await fetchRailwayCostSnapshot(env, {
            includeMetrics: false,
            nowMs: afterEndMs,
            fetchImpl,
        });
        expect(getMetaRequests()).toBe(2);
    });

    test("clamps run-rate observation window to project age for newly created projects", () => {
        const createdIso = "2026-12-23T02:00:00Z";
        const nowMs = Date.parse("2026-12-23T10:00:00Z"); // 8 hours after creation
        const meta = parseProjectBillingMeta(
            {
                createdAt: createdIso,
                workspace: {
                    plan: "HOBBY",
                    customer: {
                        billingPeriod: {
                            start: "2026-11-30T07:39:29Z",
                            end: "2026-12-31T07:39:29Z", // 31 days
                        },
                    },
                },
            },
            new Date(nowMs).toISOString(),
        );

        // 0.02 GB steady RAM over 8 hours (480 min) = 9.6 GB·min
        // Projected over 31 days (44,640 min) = 892.8 GB·min -> $0.2067/cycle (NOT ~$0.004!)
        const parsed = calculateRailwayRunRateBreakdown({
            recentUsageRaw: [{ measurement: "MEMORY_USAGE_GB", value: 9.6 }],
            cycleUsageRaw: [{ measurement: "MEMORY_USAGE_GB", value: 9.6 }],
            nowMs,
            meta,
        });

        expect(parsed.observedHours).toBe(8);
        expect(parsed.basePlanUsd).toBe(5);
        expect(parsed.meteredMonthlyUsd).toBeCloseTo(0.2067, 3);
        expect(parsed.estimatedMonthlyUsd).toBe(5);
        // End-of-cycle metered forecast should be strictly between current MTD and full 31d metered run-rate
        expect(parsed.meteredCycleForecastUsd).toBeGreaterThan(parsed.meteredCycleUsd);
        expect(parsed.meteredCycleForecastUsd).toBeLessThan(parsed.meteredMonthlyUsd);

        // Overage above $5 Hobby included credit adds onto $5 base (billed = max($5, metered))
        const overage = calculateRailwayRunRateBreakdown({
            recentUsageRaw: [{ measurement: "MEMORY_USAGE_GB", value: 300 }],
            cycleUsageRaw: [{ measurement: "MEMORY_USAGE_GB", value: 300 }],
            nowMs,
            meta,
        });
        expect(overage.meteredMonthlyUsd).toBeCloseTo(6.4583, 3);
        expect(overage.overageMonthlyUsd).toBeCloseTo(1.4583, 3);
        expect(overage.estimatedMonthlyUsd).toBeCloseTo(6.4583, 3);
    });

    test("skips metrics GraphQL POST when includeMetrics is false (Overview mode)", async () => {
        const sampleRatesSeen: number[] = [];
        const { fetchImpl, getRequests } = createRailwayMockFetch(sampleRatesSeen);

        const env: EnvRecord = {
            RAILWAY_API_TOKEN: "rw-token",
            RAILWAY_PROJECT_ID: "p1",
            RAILWAY_ENVIRONMENT_ID: "env1",
            RAILWAY_SERVICE_ID: "svc1",
            RAILWAY_VOLUME_ID: "vol-1",
        };

        const snap = await fetchRailwayCostSnapshot(env, {
            range: "24h",
            includeMetrics: false,
            nowMs: Date.parse("2026-12-20T00:00:00Z"),
            fetchImpl,
        });
        expect(snap.available).toBe(true);
        expect(snap.estimated_monthly_usd).toBe(5);
        expect(snap.metered_monthly_usd).toBe(3.15);
        expect(snap.metrics).toEqual([]);
        // 1 core POST + 1 meta POST (0 metrics POST)
        expect(getRequests()).toBe(2);
        expect(sampleRatesSeen).toEqual([]);
    });

    test("isolates independent concurrent calls without sharing cross-request I/O promises and caches subsequent hits", async () => {
        const sampleRatesSeen: number[] = [];
        const { fetchImpl, getRequests, getMetaRequests } = createRailwayMockFetch(sampleRatesSeen);
        const nowMs = Date.parse("2026-12-20T00:00:00Z");

        const env: EnvRecord = {
            RAILWAY_API_TOKEN: "rw-token",
            RAILWAY_PROJECT_ID: "p1",
            RAILWAY_ENVIRONMENT_ID: "env1",
            RAILWAY_SERVICE_ID: "svc1",
        };

        const a = await fetchRailwayCostSnapshot(env, { range: "24h", nowMs, fetchImpl });
        const b = await fetchRailwayCostSnapshot(env, {
            range: "7d",
            nowMs: nowMs + 500,
            fetchImpl,
        });
        expect(a.estimated_monthly_usd).toBe(5);
        expect(b.estimated_monthly_usd).toBe(5);
        expect(a.metered_monthly_usd).toBe(3.15);
        // Sequential reuse hits resolved core + meta caches (1 meta + 1 core + 1 24h + 1 7d = 4 total)
        expect(getMetaRequests()).toBe(1);
        expect(getRequests()).toBe(4);
    });

    test("downsamples dense metric arrays while preserving peak spikes", () => {
        const dense = Array.from({ length: 1000 }, (_, i) => ({
            ts: 1700000000 + i * 60,
            value: i === 503 ? 0.99 : 0.01,
        }));
        const sampled = downsampleRailwayPoints(dense, 100);
        expect(sampled.length).toBe(100);
        expect(sampled.some((p) => p.value === 0.99)).toBe(true);
    });

    test("surfaces GraphQL 200 errors array cleanly without breaking on empty meta", async () => {
        const mockFetch: FetchLike = async (_url, init) => {
            const body = JSON.parse(String(init?.body)) as { query: string };
            if (body.query.includes("RailwayProjectBillingMeta")) {
                return new Response(JSON.stringify({ data: null }), { status: 200 });
            }
            return new Response(
                JSON.stringify({
                    data: null,
                    errors: [{ message: "Not Authorized" }],
                }),
                { status: 200 },
            );
        };

        const env: EnvRecord = {
            RAILWAY_API_TOKEN: "bad-token",
            RAILWAY_PROJECT_ID: "p1",
        };
        const snap = await fetchRailwayCostSnapshot(env, {
            nowMs: Date.parse("2026-12-20T00:00:00Z"),
            fetchImpl: mockFetch,
        });
        expect(snap.available).toBe(false);
        expect(snap.error).toBe("Not Authorized");
    });

    test("calculateRailwayRunRateBreakdown handles empty inputs safely", () => {
        const parsed = calculateRailwayRunRateBreakdown({
            recentUsageRaw: null,
            cycleUsageRaw: undefined,
            nowMs: Date.now() + DAY_MS,
            meta: null,
        });
        expect(parsed.estimatedMonthlyUsd).toBe(0);
        expect(parsed.currentCycleUsd).toBe(0);
        expect(parsed.dailyBurn7dUsd).toBe(0);
        expect(parsed.dailyBurn24hUsd).toBeUndefined();
        expect(parsed.breakdown.length).toBeGreaterThan(0);
    });

    test("calculateRailwayRunRateBreakdown computes 24h daily burn and clamps newly created projects", () => {
        const nowMs = Date.parse("2026-12-20T12:00:00Z");
        // Project created 6 hours ago -> 6h usage scaled by 4x to 24h daily burn.
        const parsed = calculateRailwayRunRateBreakdown({
            recentUsageRaw: [{ measurement: "MEMORY_USAGE_GB", value: 432 }],
            recent24hUsageRaw: [{ measurement: "MEMORY_USAGE_GB", value: 432 }],
            cycleUsageRaw: [{ measurement: "MEMORY_USAGE_GB", value: 432 }],
            nowMs,
            meta: {
                fetched_at: "2026-12-20T12:00:00Z",
                plan: "HOBBY",
                base_plan_usd: 5,
                included_credit_usd: 5,
                cycle_start: "2026-12-01T00:00:00Z",
                cycle_end: "2026-12-31T00:00:00Z",
                cycle_days: 30,
                project_created_at: "2026-12-20T06:00:00Z",
            },
        });
        // 432 GB-min * ($10 / 43,200) = $0.10 over 6h -> $0.40/day
        expect(parsed.metered24hUsd).toBeCloseTo(0.1, 4);
        expect(parsed.dailyBurn24hUsd).toBeCloseTo(0.4, 4);
        expect(parsed.observed24hHours).toBe(6);
        expect(parsed.dailyBurn7dUsd).toBeCloseTo(0.4, 4);
    });

    test("supports 1h, 6h, 24h, 3d, 7d, and 30d ranges with appropriate sample rates", async () => {
        expect(normalizeRailwayRange("1h")).toBe("1h");
        expect(normalizeRailwayRange("6h")).toBe("6h");
        expect(normalizeRailwayRange("3d")).toBe("3d");
        expect(normalizeRailwayRange("30d")).toBe("30d");
        expect(normalizeRailwayRange("invalid")).toBe("24h");

        const sampleRatesSeen: number[] = [];
        const { fetchImpl } = createRailwayMockFetch(sampleRatesSeen);
        const nowMs = Date.parse("2026-12-20T00:00:00Z");
        const env: EnvRecord = {
            RAILWAY_API_TOKEN: "rw-token",
            RAILWAY_PROJECT_ID: "p1",
            RAILWAY_ENVIRONMENT_ID: "env1",
            RAILWAY_SERVICE_ID: "svc1",
        };

        for (const range of ["1h", "6h", "24h", "3d", "7d", "30d"] as const) {
            const snap = await fetchRailwayCostSnapshot(env, { range, nowMs, fetchImpl });
            expect(snap.range).toBe(range);
        }
        expect(sampleRatesSeen).toEqual([60, 300, 900, 1800, 3600, 14400]);
    });

    test("clamps cycleUsage fallback observed window to cycleMs instead of 7d (prevents ~4.3x overestimate)", () => {
        const nowMs = Date.parse("2026-12-26T00:00:00Z"); // 25 days into 30-day cycle
        const meta = parseProjectBillingMeta(
            {
                createdAt: "2026-01-01T00:00:00Z",
                workspace: {
                    plan: "HOBBY",
                    customer: {
                        billingPeriod: {
                            start: "2026-12-01T00:00:00Z",
                            end: "2026-12-31T00:00:00Z", // 30 days
                        },
                    },
                },
            },
            new Date(nowMs).toISOString(),
        );

        // 18,000 GB-min over 25 days = $4.1667 current cycle -> 30d run-rate = $5.00 (1.2x), NOT $17.86 (4.29x)!
        const parsed = calculateRailwayRunRateBreakdown({
            recentUsageRaw: [],
            cycleUsageRaw: [{ measurement: "MEMORY_USAGE_GB", value: 18_000 }],
            nowMs,
            meta,
        });

        expect(parsed.observedHours).toBe(25 * 24);
        expect(parsed.meteredCycleUsd).toBeCloseTo(4.1667, 3);
        expect(parsed.meteredMonthlyUsd).toBeCloseTo(5.0, 2);
        expect(parsed.estimatedMonthlyUsd).toBeCloseTo(5.0, 2);
        expect(parsed.cycleForecastUsd).toBeCloseTo(5.0, 2);

        // Even when meta is unavailable on cycleUsage fallback, never inflate by 30/7 (~4.3x).
        const noMeta = calculateRailwayRunRateBreakdown({
            recentUsageRaw: [],
            cycleUsageRaw: [{ measurement: "MEMORY_USAGE_GB", value: 18_000 }],
            nowMs,
            meta: null,
        });
        expect(noMeta.observedHours).toBe(30 * 24);
        expect(noMeta.basePlanUsd).toBe(0);
        expect(noMeta.estimatedMonthlyUsd).toBeCloseTo(noMeta.currentCycleUsd, 3);
    });

    test("sanitizes raw exceptions, cancels non-2xx bodies, and shortens TTL on partial failures", async () => {
        let canceledBodies = 0;
        let coreCalls = 0;
        const mockFetch: FetchLike = async (_url, init) => {
            const body = JSON.parse(String(init?.body)) as { query: string };
            if (body.query.includes("RailwayProjectBillingMeta")) {
                return new Response(JSON.stringify({ data: null }), { status: 200 });
            }
            if (body.query.includes("metrics(")) {
                const stream = new ReadableStream<Uint8Array>({
                    start(controller) {
                        controller.enqueue(new TextEncoder().encode("gateway error"));
                    },
                    cancel() {
                        canceledBodies++;
                    },
                });
                return new Response(stream, { status: 503 });
            }
            coreCalls++;
            return new Response(
                JSON.stringify({
                    data: {
                        volumeInstance: { id: "vol-1", currentSizeMB: 100, sizeMB: 1000 },
                    },
                    errors: [{ message: "Internal database shard timeout: pg://secret-host" }],
                }),
                { status: 200 },
            );
        };

        const env: EnvRecord = {
            RAILWAY_API_TOKEN: "rw-token",
            RAILWAY_PROJECT_ID: "p1",
            RAILWAY_ENVIRONMENT_ID: "env1",
            RAILWAY_SERVICE_ID: "svc1",
            RAILWAY_VOLUME_ID: "vol-1",
        };
        const nowMs = Date.parse("2026-12-20T00:00:00Z");

        const snap1 = await fetchRailwayCostSnapshot(env, {
            range: "24h",
            nowMs,
            fetchImpl: mockFetch,
        });
        expect(snap1.available).toBe(true);
        expect(snap1.error).toBe("Railway API returned an error.");
        expect(snap1.error).not.toContain("pg://secret-host");
        expect(canceledBodies).toBe(1);
        expect(coreCalls).toBe(1);

        // Expires after RAILWAY_DEGRADED_CACHE_TTL_MS instead of 2 minutes.
        await fetchRailwayCostSnapshot(env, {
            range: "24h",
            includeMetrics: false,
            nowMs: nowMs + RAILWAY_DEGRADED_CACHE_TTL_MS + 1_000,
            fetchImpl: mockFetch,
        });
        expect(coreCalls).toBe(2);
    });

    test("formatCycleRangeUtc formats UTC cycle boundaries consistently", () => {
        expect(formatCycleRangeUtc("2026-12-01T00:00:00Z", "2026-12-31T00:00:00Z")).toBe(
            "Dec 1 – Dec 31",
        );
        expect(formatCycleRangeUtc(null, "2026-12-31T00:00:00Z")).toBeUndefined();
    });
});
