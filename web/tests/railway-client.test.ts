import { beforeEach, describe, expect, test } from "bun:test";
import type { EnvRecord } from "../server/utils/env";
import {
    downsampleRailwayPoints,
    fetchRailwayCostSnapshot,
    parseRailwayBreakdown,
    resetRailwayCacheForTest,
} from "../server/utils/railway-client";
import type { FetchLike } from "../server/utils/voicett-client";

function createRailwayMockFetch(sampleRatesSeen: number[]): {
    fetchImpl: FetchLike;
    getRequests: () => number;
} {
    let requests = 0;
    const fetchImpl: FetchLike = async (_url, init) => {
        requests++;
        const body = JSON.parse(String(init?.body)) as {
            query: string;
            variables?: { sampleRateSeconds?: number; measurements?: string[] };
        };
        if (body.query.includes("RailwayCoreSnapshot")) {
            return new Response(
                JSON.stringify({
                    data: {
                        estimatedUsage: [
                            { measurement: "CPU_USAGE", estimatedValue: 2160, projectId: "p1" },
                            {
                                measurement: "MEMORY_USAGE_GB",
                                estimatedValue: 8640,
                                projectId: "p1",
                            },
                            {
                                measurement: "DISK_USAGE_GB",
                                estimatedValue: 43200,
                                projectId: "p1",
                            },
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
    return { fetchImpl, getRequests: () => requests };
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

    test("consolidates core metadata into 1 GraphQL POST and reuses cache across ranges", async () => {
        const sampleRatesSeen: number[] = [];
        const { fetchImpl, getRequests } = createRailwayMockFetch(sampleRatesSeen);

        const env: EnvRecord = {
            RAILWAY_API_TOKEN: "rw-token",
            RAILWAY_PROJECT_ID: "p1",
            RAILWAY_ENVIRONMENT_ID: "env1",
            RAILWAY_SERVICE_ID: "svc1",
            RAILWAY_VOLUME_ID: "vol-1",
        };

        // 1 consolidated core POST + 1 metrics POST = 2 total POSTs (down from 5)
        const snap1 = await fetchRailwayCostSnapshot(env, {
            range: "24h",
            nowMs: 1_000_000,
            fetchImpl,
        });
        expect(snap1.configured).toBe(true);
        expect(snap1.available).toBe(true);
        expect(snap1.cached).toBe(false);
        expect(snap1.estimated_monthly_usd).toBe(3.15);
        expect(snap1.volume?.usage_ratio).toBe(0.25);
        expect(snap1.latest_deployment?.status).toBe("SUCCESS");
        expect(snap1.metrics[0]?.points[0]?.ts).toBe(1700000000);
        expect(getRequests()).toBe(2);
        expect(sampleRatesSeen).toEqual([900]);

        // Cache hit avoids additional GraphQL calls
        const snap2 = await fetchRailwayCostSnapshot(env, {
            range: "24h",
            nowMs: 1_030_000,
            fetchImpl,
        });
        expect(snap2.cached).toBe(true);
        expect(getRequests()).toBe(2);

        // Switching to 7d reuses cached core and only issues 1 metrics query
        const snap7d = await fetchRailwayCostSnapshot(env, {
            range: "7d",
            nowMs: 1_040_000,
            fetchImpl,
        });
        expect(snap7d.range).toBe("7d");
        expect(snap7d.estimated_monthly_usd).toBe(3.15);
        expect(getRequests()).toBe(3);
        expect(sampleRatesSeen).toEqual([900, 3600]);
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
            nowMs: 1_000_000,
            fetchImpl,
        });
        expect(snap.available).toBe(true);
        expect(snap.estimated_monthly_usd).toBe(3.15);
        expect(snap.metrics).toEqual([]);
        expect(getRequests()).toBe(1);
        expect(sampleRatesSeen).toEqual([]);
    });

    test("coalesces concurrent in-flight requests for the same core and range", async () => {
        const sampleRatesSeen: number[] = [];
        const { fetchImpl, getRequests } = createRailwayMockFetch(sampleRatesSeen);

        const env: EnvRecord = {
            RAILWAY_API_TOKEN: "rw-token",
            RAILWAY_PROJECT_ID: "p1",
            RAILWAY_ENVIRONMENT_ID: "env1",
            RAILWAY_SERVICE_ID: "svc1",
        };

        const [a, b] = await Promise.all([
            fetchRailwayCostSnapshot(env, { range: "24h", nowMs: 1_000_000, fetchImpl }),
            fetchRailwayCostSnapshot(env, { range: "7d", nowMs: 1_000_000, fetchImpl }),
        ]);
        expect(a.estimated_monthly_usd).toBe(3.15);
        expect(b.estimated_monthly_usd).toBe(3.15);
        // 1 shared core query + 1 24h metrics + 1 7d metrics = 3 total
        expect(getRequests()).toBe(3);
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

    test("surfaces GraphQL 200 errors array cleanly", async () => {
        const mockFetch: FetchLike = async () =>
            new Response(
                JSON.stringify({
                    data: null,
                    errors: [{ message: "Not Authorized" }],
                }),
                { status: 200 },
            );

        const env: EnvRecord = {
            RAILWAY_API_TOKEN: "bad-token",
            RAILWAY_PROJECT_ID: "p1",
        };
        const snap = await fetchRailwayCostSnapshot(env, { fetchImpl: mockFetch });
        expect(snap.available).toBe(false);
        expect(snap.error).toBe("Not Authorized");
    });

    test("parseRailwayBreakdown handles empty inputs safely", () => {
        const parsed = parseRailwayBreakdown(null, undefined);
        expect(parsed.estimatedMonthlyUsd).toBe(0);
        expect(parsed.breakdown.length).toBeGreaterThan(0);
    });
});
