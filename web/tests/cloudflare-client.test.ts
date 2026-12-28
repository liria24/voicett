import { beforeEach, describe, expect, test } from "vitest";

import {
    CLOUDFLARE_DEGRADED_CACHE_TTL_MS,
    fetchCloudflareCostSnapshot,
    resetCloudflareCacheForTest,
} from "../server/utils/cloudflare/cost-api";
import {
    calculateCloudflareCostBreakdown,
    estimateMeanCpuMsFromQuantiles,
    normalizeCloudflareRange,
} from "../server/utils/cloudflare/cost-calc";
import type { EnvRecord } from "../server/utils/env";
import type { FetchLike } from "../server/utils/http-client";

function createCloudflareMockFetch(): {
    fetchImpl: FetchLike;
    getRequests: () => number;
} {
    let requests = 0;
    const fetchImpl: FetchLike = async (input) => {
        requests++;
        const url =
            typeof input === "string" ? input : input instanceof URL ? input.href : input.url;

        if (url.includes("/graphql")) {
            return new Response(
                JSON.stringify({
                    data: {
                        viewer: {
                            accounts: [
                                {
                                    workersTotals: [
                                        {
                                            sum: {
                                                requests: 120_000,
                                                errors: 3,
                                                subrequests: 42_000,
                                            },
                                            quantiles: { cpuTimeP50: 4_500, cpuTimeP99: 18_200 },
                                        },
                                    ],
                                    workersSeries: [
                                        {
                                            dimensions: { datetimeHour: "2026-12-23T12:00:00Z" },
                                            sum: { requests: 410, errors: 0 },
                                            quantiles: { cpuTimeP50: 3_800, cpuTimeP99: 14_200 },
                                        },
                                        {
                                            dimensions: { datetimeHour: "2026-12-23T13:00:00Z" },
                                            sum: { requests: 520, errors: 1 },
                                            quantiles: { cpuTimeP50: 5_200, cpuTimeP99: 21_500 },
                                        },
                                    ],
                                    d1Analytics: [
                                        {
                                            sum: {
                                                readQueries: 8_322,
                                                writeQueries: 2_943,
                                                rowsRead: 17_750,
                                                rowsWritten: 3_148,
                                            },
                                        },
                                    ],
                                    d1Storage: [
                                        {
                                            dimensions: { date: "2026-12-23" },
                                            max: { databaseSizeBytes: 417_792 },
                                        },
                                    ],
                                },
                            ],
                        },
                    },
                    errors: null,
                }),
                { status: 200 },
            );
        }

        if (url.includes("/deployments")) {
            return new Response(
                JSON.stringify({
                    success: true,
                    result: {
                        deployments: [
                            {
                                id: "cf-dep-1",
                                source: "wrangler",
                                created_on: "2026-12-23T12:30:00Z",
                                annotations: { "workers/triggered_by": "deployment" },
                                versions: [{ version_id: "ver-1", percentage: 100 }],
                            },
                            {
                                id: "cf-dep-2",
                                source: "cf_cli",
                                created_on: "2026-12-23T10:00:00Z",
                                annotations: { "workers/triggered_by": "secret" },
                                versions: [{ version_id: "ver-0", percentage: 100 }],
                            },
                        ],
                    },
                }),
                { status: 200 },
            );
        }

        return new Response(JSON.stringify({}), { status: 404 });
    };

    return { fetchImpl, getRequests: () => requests };
}

describe("Cloudflare Web cost & metrics client", () => {
    beforeEach(() => {
        resetCloudflareCacheForTest();
    });

    test("returns unconfigured snapshot cleanly when credentials are missing", async () => {
        const snap = await fetchCloudflareCostSnapshot({});
        expect(snap.configured).toBe(false);
        expect(snap.available).toBe(false);
        expect(snap.script_name).toBe("voicett-web");
        expect(snap.deployments).toEqual([]);
    });

    test("fetches GraphQL analytics + deployments, computes Paid plan cost, and caches", async () => {
        const { fetchImpl, getRequests } = createCloudflareMockFetch();
        const env: EnvRecord = {
            CLOUDFLARE_API_TOKEN: "cf-token",
            CLOUDFLARE_ACCOUNT_ID: "acct-123",
            CLOUDFLARE_WORKERS_PLAN: "paid",
        };
        const nowMs = Date.parse("2026-12-23T14:00:00Z");

        const snap1 = await fetchCloudflareCostSnapshot(env, { range: "24h", nowMs, fetchImpl });
        expect(snap1.configured).toBe(true);
        expect(snap1.available).toBe(true);
        expect(snap1.cached).toBe(false);
        expect(snap1.plan).toBe("paid");
        expect(snap1.estimated_monthly_usd).toBe(5);
        expect(snap1.overage_monthly_usd).toBe(0);
        expect(snap1.overage_cycle_usd).toBe(0);
        expect(snap1.worker_summary?.requests).toBe(120_000);
        expect(snap1.worker_summary?.cpu_p50_ms).toBe(4.5);
        expect(snap1.worker_summary?.cpu_p99_ms).toBe(18.2);
        expect(snap1.d1?.database_size_bytes).toBe(417_792);
        expect(snap1.d1?.rows_read).toBe(17_750);
        expect(snap1.metrics.length).toBe(2);
        expect(snap1.metrics[0]?.cpu_p50_ms).toBe(3.8);
        expect(snap1.metrics[0]?.cpu_p99_ms).toBe(14.2);
        expect(snap1.metrics[1]?.cpu_p99_ms).toBe(21.5);
        expect(snap1.deployments.length).toBe(2);
        expect(snap1.latest_deployment?.id).toBe("cf-dep-1");
        expect(snap1.latest_deployment?.triggered_by).toBe("deployment");
        expect(getRequests()).toBe(2);

        // Cache hit within 2m avoids refetch
        const snap2 = await fetchCloudflareCostSnapshot(env, {
            range: "24h",
            nowMs: nowMs + 30_000,
            fetchImpl,
        });
        expect(snap2.cached).toBe(true);
        expect(getRequests()).toBe(2);
    });

    test("computes Free plan ($0) and Paid overage costs accurately", () => {
        const free = calculateCloudflareCostBreakdown({
            plan: "free",
            worker: {
                requests: 50_000,
                errors: 0,
                subrequests: 1_000,
                cpu_p50_ms: 2,
                cpu_p99_ms: 8,
            },
            d1: {
                database_size_bytes: 1_000_000,
                storage_limit_bytes: 5 * 1024 ** 3,
                usage_ratio: 0.0002,
                read_queries: 100,
                write_queries: 50,
                rows_read: 500,
                rows_written: 100,
            },
            observedMs: 15 * 24 * 3600 * 1000,
            cycleMs: 30 * 24 * 3600 * 1000,
        });
        expect(free.estimatedMonthlyUsd).toBe(0);
        expect(free.breakdown.some((b) => b.key === "base_plan")).toBe(false);

        // Paid overage: 10M requests in half a month -> 20M projected (+10M overage = +$3.00)
        const paidOverage = calculateCloudflareCostBreakdown({
            plan: "paid",
            worker: {
                requests: 10_000_000,
                errors: 0,
                subrequests: 0,
                cpu_p50_ms: 1,
                cpu_p99_ms: 2,
            },
            d1: null,
            observedMs: 15 * 24 * 3600 * 1000,
            cycleMs: 30 * 24 * 3600 * 1000,
        });
        expect(paidOverage.estimatedMonthlyUsd).toBe(8); // $5 base + $3 request overage
        expect(paidOverage.overageMonthlyUsd).toBe(3);
        expect(paidOverage.overageCycleUsd).toBe(0);
        const reqRow = paidOverage.breakdown.find((b) => b.key === "workers_requests");
        expect(reqRow?.usage_ratio).toBe(2); // 20M projected / 10M included
    });

    test("selects appropriate Cloudflare GraphQL time dimensions across 1h, 6h, 24h, 3d, 7d, and 30d", async () => {
        expect(normalizeCloudflareRange("1h")).toBe("1h");
        expect(normalizeCloudflareRange("6h")).toBe("6h");
        expect(normalizeCloudflareRange("3d")).toBe("3d");
        expect(normalizeCloudflareRange("30d")).toBe("30d");
        expect(normalizeCloudflareRange("unknown")).toBe("24h");

        const seenQueries: string[] = [];
        const mockFetch: FetchLike = async (input, init) => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url.includes("/graphql")) {
                const body = JSON.parse(String(init?.body)) as { query: string };
                seenQueries.push(body.query);
                const seriesRow = body.query.includes("datetimeMinute")
                    ? {
                          dimensions: { datetimeMinute: "2026-12-23T13:45:00Z" },
                          sum: { requests: 12, errors: 0 },
                          quantiles: { cpuTimeP50: 2500 },
                      }
                    : body.query.includes("datetimeFiveMinutes")
                      ? {
                            dimensions: { datetimeFiveMinutes: "2026-12-23T13:30:00Z" },
                            sum: { requests: 45, errors: 0 },
                            quantiles: { cpuTimeP50: 3100 },
                        }
                      : body.query.includes("date_ASC")
                        ? {
                              dimensions: { date: "2026-12-20" },
                              sum: { requests: 4200, errors: 1 },
                              quantiles: { cpuTimeP50: 4100 },
                          }
                        : {
                              dimensions: { datetimeHour: "2026-12-23T12:00:00Z" },
                              sum: { requests: 300, errors: 0 },
                              quantiles: { cpuTimeP50: 3600 },
                          };
                return new Response(
                    JSON.stringify({
                        data: {
                            viewer: {
                                accounts: [
                                    {
                                        workersTotals: [
                                            {
                                                sum: {
                                                    requests: 1000,
                                                    errors: 0,
                                                    subrequests: 100,
                                                },
                                                quantiles: { cpuTimeP50: 3000, cpuTimeP99: 10000 },
                                            },
                                        ],
                                        workersSeries: [seriesRow],
                                        d1Analytics: [
                                            {
                                                sum: {
                                                    readQueries: 10,
                                                    writeQueries: 5,
                                                    rowsRead: 20,
                                                    rowsWritten: 5,
                                                },
                                            },
                                        ],
                                        d1Storage: [
                                            {
                                                dimensions: { date: "2026-12-23" },
                                                max: { databaseSizeBytes: 4096 },
                                            },
                                        ],
                                    },
                                ],
                            },
                        },
                    }),
                    { status: 200 },
                );
            }
            return new Response(JSON.stringify({ success: true, result: { deployments: [] } }), {
                status: 200,
            });
        };

        const env: EnvRecord = {
            CLOUDFLARE_API_TOKEN: "cf-token",
            CLOUDFLARE_ACCOUNT_ID: "acct-123",
        };
        const nowMs = Date.parse("2026-12-23T14:00:00Z");

        const s1h = await fetchCloudflareCostSnapshot(env, {
            range: "1h",
            nowMs,
            fetchImpl: mockFetch,
        });
        const s6h = await fetchCloudflareCostSnapshot(env, {
            range: "6h",
            nowMs,
            fetchImpl: mockFetch,
        });
        const s3d = await fetchCloudflareCostSnapshot(env, {
            range: "3d",
            nowMs,
            fetchImpl: mockFetch,
        });
        const s30d = await fetchCloudflareCostSnapshot(env, {
            range: "30d",
            nowMs,
            fetchImpl: mockFetch,
        });

        expect(s1h.metrics[0]?.requests).toBe(12);
        expect(s6h.metrics[0]?.requests).toBe(45);
        expect(s3d.metrics[0]?.requests).toBe(300);
        expect(s30d.metrics[0]?.ts).toBe(Date.parse("2026-12-20T00:00:00Z") / 1000);
        expect(seenQueries[0]).toContain("datetimeMinute");
        expect(seenQueries[1]).toContain("datetimeFiveMinutes");
        expect(seenQueries[2]).toContain("datetimeHour");
        expect(seenQueries[3]).toContain("date_ASC");
    });

    test("estimates mean CPU from valid multi-quantiles (never nonexistent sum/avg cpuTime) and aligns Free-plan daily units", async () => {
        // Multi-quantile trapezoidal estimate captures right-skewed tail accurately.
        const meanSkewed = estimateMeanCpuMsFromQuantiles({
            requests: 1_000_000,
            errors: 0,
            subrequests: 0,
            cpu_p25_ms: 1,
            cpu_p50_ms: 2,
            cpu_p75_ms: 4,
            cpu_p90_ms: 10,
            cpu_p99_ms: 50,
            cpu_p999_ms: 120,
        });
        expect(meanSkewed).toBeCloseTo(6.01, 2);

        // Constant distribution yields exact value.
        const meanConst = estimateMeanCpuMsFromQuantiles({
            requests: 100,
            errors: 0,
            subrequests: 0,
            cpu_p25_ms: 5,
            cpu_p50_ms: 5,
            cpu_p75_ms: 5,
            cpu_p90_ms: 5,
            cpu_p99_ms: 5,
            cpu_p999_ms: 5,
        });
        expect(meanConst).toBe(5);

        // Free-plan breakdown displays daily averages matching "/ day" quotas.
        const free = calculateCloudflareCostBreakdown({
            plan: "free",
            worker: {
                requests: 150_000,
                errors: 0,
                subrequests: 0,
                cpu_p50_ms: 2,
                cpu_p99_ms: 8,
            },
            d1: {
                database_size_bytes: 1_000_000,
                storage_limit_bytes: 5 * 1024 ** 3,
                usage_ratio: 0.0002,
                read_queries: 100,
                write_queries: 50,
                rows_read: 1_500_000,
                rows_written: 15_000,
            },
            observedMs: 15 * 24 * 3600 * 1000,
            cycleMs: 30 * 24 * 3600 * 1000,
        });
        const reqRow = free.breakdown.find((b) => b.key === "workers_requests");
        const readRow = free.breakdown.find((b) => b.key === "d1_rows_read");
        const writeRow = free.breakdown.find((b) => b.key === "d1_rows_written");
        expect(reqRow?.current_value).toBe(10_000);
        expect(reqRow?.display_usage).toContain("/ day");
        expect(reqRow?.included_quota).toBe("100K / day");
        expect(readRow?.current_value).toBe(100_000);
        expect(readRow?.display_usage).toContain("/ day");
        expect(writeRow?.current_value).toBe(1_000);
        expect(writeRow?.display_usage).toContain("/ day");

        // Verify GraphQL query asks for valid quantiles and NEVER nonexistent sum/avg cpuTime.
        const seenQueries: string[] = [];
        const mockFetch: FetchLike = async (input, init) => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url.includes("/graphql")) {
                const body = JSON.parse(String(init?.body)) as { query: string };
                seenQueries.push(body.query);
                return new Response(
                    JSON.stringify({
                        data: {
                            viewer: {
                                accounts: [
                                    {
                                        workersTotals: [
                                            {
                                                sum: { requests: 1000, errors: 0, subrequests: 10 },
                                                quantiles: {
                                                    cpuTimeP25: 1_000,
                                                    cpuTimeP50: 2_000,
                                                    cpuTimeP75: 4_000,
                                                    cpuTimeP90: 10_000,
                                                    cpuTimeP99: 50_000,
                                                    cpuTimeP999: 120_000,
                                                },
                                            },
                                        ],
                                        workersSeries: [],
                                        d1Analytics: [],
                                        d1Storage: [],
                                    },
                                ],
                            },
                        },
                    }),
                    { status: 200 },
                );
            }
            return new Response(JSON.stringify({ result: { deployments: [] } }), { status: 200 });
        };

        const snap = await fetchCloudflareCostSnapshot(
            { CLOUDFLARE_API_TOKEN: "t", CLOUDFLARE_ACCOUNT_ID: "a" },
            { range: "24h", nowMs: Date.parse("2026-12-23T14:00:00Z"), fetchImpl: mockFetch },
        );
        expect(seenQueries[0]).toContain("cpuTimeP25");
        expect(seenQueries[0]).toContain("cpuTimeP999");
        expect(seenQueries[0]).not.toMatch(/\b(?:sum|avg)\s*\{[^}]*cpuTime/i);
        expect(snap.worker_summary?.estimated_cpu_mean_ms).toBeCloseTo(6.01, 2);
    });

    test("decouples range-independent core data from series cache on range switch", async () => {
        let graphqlCalls = 0;
        let deployCalls = 0;
        const queries: string[] = [];
        const mockFetch: FetchLike = async (input, init) => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url.includes("/deployments")) {
                deployCalls++;
                return new Response(
                    JSON.stringify({
                        result: {
                            deployments: [{ id: "d1", created_on: "2026-12-23T12:00:00Z" }],
                        },
                    }),
                    { status: 200 },
                );
            }
            graphqlCalls++;
            const body = JSON.parse(String(init?.body)) as { query: string };
            queries.push(body.query);
            return new Response(
                JSON.stringify({
                    data: {
                        viewer: {
                            accounts: [
                                {
                                    workersTotals: [
                                        {
                                            sum: { requests: 5000, errors: 0, subrequests: 100 },
                                            quantiles: { cpuTimeP50: 2_000, cpuTimeP99: 8_000 },
                                        },
                                    ],
                                    workersSeries: [
                                        {
                                            dimensions: { datetimeHour: "2026-12-23T12:00:00Z" },
                                            sum: { requests: 100, errors: 0 },
                                            quantiles: { cpuTimeP50: 2_000 },
                                        },
                                    ],
                                    d1Analytics: [],
                                    d1Storage: [],
                                },
                            ],
                        },
                    },
                }),
                { status: 200 },
            );
        };

        const env: EnvRecord = { CLOUDFLARE_API_TOKEN: "t", CLOUDFLARE_ACCOUNT_ID: "a" };
        const nowMs = Date.parse("2026-12-23T14:00:00Z");

        const s24 = await fetchCloudflareCostSnapshot(env, {
            range: "24h",
            nowMs,
            fetchImpl: mockFetch,
        });
        expect(s24.deployments.length).toBe(1);
        expect(graphqlCalls).toBe(1);
        expect(deployCalls).toBe(1);

        // Switching to 7d reuses cached core & deployments and queries only workersSeries.
        const s7d = await fetchCloudflareCostSnapshot(env, {
            range: "7d",
            nowMs: nowMs + 10_000,
            fetchImpl: mockFetch,
        });
        expect(s7d.deployments.length).toBe(1);
        expect(s7d.worker_summary?.requests).toBe(5000);
        expect(graphqlCalls).toBe(2);
        expect(deployCalls).toBe(1);
        expect(queries[1]).toContain("WebWorkersSeries");
        expect(queries[1]).not.toContain("workersTotals");

        // Overview mode (`includeMetrics: false`) skips workersSeries entirely when cold.
        resetCloudflareCacheForTest();
        const queriesCoreOnly: string[] = [];
        const coreOnlySnap = await fetchCloudflareCostSnapshot(env, {
            range: "24h",
            includeMetrics: false,
            nowMs,
            fetchImpl: async (input, init) => {
                const url =
                    typeof input === "string"
                        ? input
                        : input instanceof URL
                          ? input.href
                          : input.url;
                if (url.includes("/graphql")) {
                    queriesCoreOnly.push(String(init?.body));
                }
                return mockFetch(input, init);
            },
        });
        expect(coreOnlySnap.available).toBe(true);
        expect(coreOnlySnap.metrics).toEqual([]);
        expect(queriesCoreOnly[0]).toContain("WebCostCore");
        expect(queriesCoreOnly[0]).not.toContain("workersSeries");
    });

    test("sanitizes errors, cancels unread non-2xx bodies, and uses short degraded TTL on partial failures", async () => {
        let canceledBodies = 0;
        let deployCalls = 0;
        let graphqlCalls = 0;
        const mockFetch: FetchLike = async (input) => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url.includes("/deployments")) {
                deployCalls++;
                const stream = new ReadableStream<Uint8Array>({
                    start(controller) {
                        controller.enqueue(new TextEncoder().encode("internal stack trace secret"));
                    },
                    cancel() {
                        canceledBodies++;
                    },
                });
                return new Response(stream, { status: 502 });
            }
            graphqlCalls++;
            return new Response(
                JSON.stringify({
                    data: {
                        viewer: {
                            accounts: [
                                {
                                    workersTotals: [
                                        {
                                            sum: { requests: 1000, errors: 0, subrequests: 10 },
                                            quantiles: { cpuTimeP50: 2_000, cpuTimeP99: 6_000 },
                                        },
                                    ],
                                    workersSeries: [
                                        {
                                            dimensions: { datetimeHour: "2026-12-23T12:00:00Z" },
                                            sum: { requests: 100, errors: 0 },
                                            quantiles: { cpuTimeP50: 2_000 },
                                        },
                                    ],
                                    d1Analytics: [],
                                    d1Storage: [],
                                },
                            ],
                        },
                    },
                }),
                { status: 200 },
            );
        };

        const env: EnvRecord = { CLOUDFLARE_API_TOKEN: "t", CLOUDFLARE_ACCOUNT_ID: "a" };
        const nowMs = Date.parse("2026-12-23T14:00:00Z");

        const s1 = await fetchCloudflareCostSnapshot(env, {
            range: "24h",
            nowMs,
            fetchImpl: mockFetch,
        });
        expect(s1.available).toBe(true); // GraphQL succeeded, deployments 502 -> partial failure
        expect(s1.error).toBe("Cloudflare deployments returned HTTP 502.");
        expect(canceledBodies).toBe(1);
        expect(deployCalls).toBe(1);
        expect(graphqlCalls).toBe(1);

        // Still cached within short degraded TTL (10s < 20s)
        const s2 = await fetchCloudflareCostSnapshot(env, {
            range: "24h",
            nowMs: nowMs + 10_000,
            fetchImpl: mockFetch,
        });
        expect(s2.cached).toBe(true);
        expect(deployCalls).toBe(1);
        expect(graphqlCalls).toBe(1);

        // Core expires after CLOUDFLARE_DEGRADED_CACHE_TTL_MS instead of 2 minutes (series still warm -> refreshes core only).
        await fetchCloudflareCostSnapshot(env, {
            range: "24h",
            nowMs: nowMs + CLOUDFLARE_DEGRADED_CACHE_TTL_MS + 1_000,
            fetchImpl: mockFetch,
        });
        expect(deployCalls).toBe(2);
        expect(graphqlCalls).toBe(2);
    });
});
