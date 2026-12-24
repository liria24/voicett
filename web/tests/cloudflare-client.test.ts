import { beforeEach, describe, expect, test } from "bun:test";
import type { EnvRecord } from "../server/utils/env";
import {
    calculateCloudflareCostBreakdown,
    fetchCloudflareCostSnapshot,
    resetCloudflareCacheForTest,
} from "../server/utils/cloudflare-client";
import type { FetchLike } from "../server/utils/voicett-client";

function createCloudflareMockFetch(): {
    fetchImpl: FetchLike;
    getRequests: () => number;
} {
    let requests = 0;
    const fetchImpl: FetchLike = async (input) => {
        requests++;
        const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;

        if (url.includes("/graphql")) {
            return new Response(
                JSON.stringify({
                    data: {
                        viewer: {
                            accounts: [
                                {
                                    workersTotals: [
                                        {
                                            sum: { requests: 120_000, errors: 3, subrequests: 42_000 },
                                            quantiles: { cpuTimeP50: 4_500, cpuTimeP99: 18_200 },
                                        },
                                    ],
                                    workersSeries: [
                                        {
                                            dimensions: { datetimeHour: "2026-12-23T12:00:00Z" },
                                            sum: { requests: 410, errors: 0 },
                                            quantiles: { cpuTimeP50: 3_800 },
                                        },
                                        {
                                            dimensions: { datetimeHour: "2026-12-23T13:00:00Z" },
                                            sum: { requests: 520, errors: 1 },
                                            quantiles: { cpuTimeP50: 5_200 },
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
        expect(snap1.worker_summary?.requests).toBe(120_000);
        expect(snap1.worker_summary?.cpu_p50_ms).toBe(4.5);
        expect(snap1.worker_summary?.cpu_p99_ms).toBe(18.2);
        expect(snap1.d1?.database_size_bytes).toBe(417_792);
        expect(snap1.d1?.rows_read).toBe(17_750);
        expect(snap1.metrics.length).toBe(2);
        expect(snap1.metrics[0]?.cpu_p50_ms).toBe(3.8);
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
            worker: { requests: 50_000, errors: 0, subrequests: 1_000, cpu_p50_ms: 2, cpu_p99_ms: 8 },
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
    });
});
