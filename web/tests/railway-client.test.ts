import { beforeEach, describe, expect, test } from "bun:test";
import type { EnvRecord } from "../src/server/env";
import {
    downsampleRailwayPoints,
    fetchRailwayCostSnapshot,
    parseRailwayBreakdown,
    resetRailwayCacheForTest,
} from "../src/server/railway-client";
import type { FetchLike } from "../src/server/voicett-client";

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

    test("parses estimatedUsage, usage, metrics, volume, and deployment and caches result", async () => {
        let requests = 0;
        const sampleRatesSeen: number[] = [];
        const mockFetch: FetchLike = async (_url, init) => {
            requests++;
            const body = JSON.parse(String(init?.body)) as {
                query: string;
                variables?: { sampleRateSeconds?: number; measurements?: string[] };
            };
            if (body.query.includes("estimatedUsage")) {
                return new Response(
                    JSON.stringify({
                        data: {
                            estimatedUsage: [
                                { measurement: "CPU_USAGE", estimatedValue: 2160, projectId: "p1" },
                                { measurement: "MEMORY_USAGE_GB", estimatedValue: 8640, projectId: "p1" },
                                { measurement: "DISK_USAGE_GB", estimatedValue: 43200, projectId: "p1" },
                            ],
                        },
                    }),
                    { status: 200 },
                );
            }
            if (body.query.includes("usage(")) {
                return new Response(
                    JSON.stringify({
                        data: {
                            usage: [
                                { measurement: "CPU_USAGE", value: 1000 },
                                { measurement: "MEMORY_USAGE_GB", value: 4000 },
                            ],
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
            if (body.query.includes("volumeInstance")) {
                return new Response(
                    JSON.stringify({
                        data: {
                            volumeInstance: { id: "vol-1", currentSizeMB: 256, sizeMB: 1024 },
                        },
                    }),
                    { status: 200 },
                );
            }
            return new Response(
                JSON.stringify({
                    data: {
                        deployments: {
                            edges: [{ node: { id: "dep-1", status: "SUCCESS", createdAt: "2026-12-23T01:00:00Z" } }],
                        },
                    },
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

        const snap1 = await fetchRailwayCostSnapshot(env, {
            range: "24h",
            nowMs: 1_000_000,
            fetchImpl: mockFetch,
        });
        expect(snap1.configured).toBe(true);
        expect(snap1.available).toBe(true);
        expect(snap1.cached).toBe(false);
        expect(snap1.estimated_monthly_usd).toBe(3.15);
        expect(snap1.volume?.usage_ratio).toBe(0.25);
        expect(snap1.latest_deployment?.status).toBe("SUCCESS");
        // Metric points sorted ascending by timestamp
        expect(snap1.metrics[0]?.points[0]?.ts).toBe(1700000000);
        expect(requests).toBe(5);
        expect(sampleRatesSeen).toEqual([900]);

        // Cache hit avoids additional GraphQL calls
        const snap2 = await fetchRailwayCostSnapshot(env, {
            range: "24h",
            nowMs: 1_030_000,
            fetchImpl: mockFetch,
        });
        expect(snap2.cached).toBe(true);
        expect(requests).toBe(5);

        // Switching to 7d reuses cached core billing/volume/deployment and only fetches 1 metrics query
        const snap7d = await fetchRailwayCostSnapshot(env, {
            range: "7d",
            nowMs: 1_040_000,
            fetchImpl: mockFetch,
        });
        expect(snap7d.range).toBe("7d");
        expect(snap7d.estimated_monthly_usd).toBe(3.15);
        expect(requests).toBe(6);
        expect(sampleRatesSeen).toEqual([900, 3600]);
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
