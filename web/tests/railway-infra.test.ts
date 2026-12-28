import { beforeEach, describe, expect, test } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import type { FetchLike } from "../server/utils/http-client";
import {
    fetchRailwayInfraSnapshot,
    resetRailwayInfraCacheForTest,
    verifyRailwayDeploymentOwnership,
} from "../server/utils/railway/infra-snapshot";
import { fetchRailwayLogsSnapshot } from "../server/utils/railway/logs-snapshot";
import { createRailwayLogSseResponse } from "../server/utils/railway/logs-stream";
import type { RailwayWebSocketLike } from "../server/utils/railway/logs-stream";

const TEST_ENV: EnvRecord = {
    RAILWAY_API_TOKEN: "rw-test-token",
    RAILWAY_PROJECT_ID: "proj-1",
    RAILWAY_ENVIRONMENT_ID: "env-1",
    RAILWAY_SERVICE_ID: "svc-1",
    RAILWAY_VOLUME_ID: "vol-1",
};

class MockRailwayWebSocket implements RailwayWebSocketLike {
    readonly sent: string[] = [];
    closed = false;
    private listeners: Record<string, Set<(ev: unknown) => void>> = {
        message: new Set(),
        close: new Set(),
        error: new Set(),
        open: new Set(),
    };

    send(data: string): void {
        this.sent.push(data);
        if (this.onSend) {
            this.onSend(data);
        }
    }

    onSend?: (data: string) => void;

    close(): void {
        this.closed = true;
    }

    addEventListener(type: string, listener: (ev: never) => void): void {
        this.listeners[type]?.add(listener as (ev: unknown) => void);
    }

    removeEventListener(type: string, listener: (ev: never) => void): void {
        this.listeners[type]?.delete(listener as (ev: unknown) => void);
    }

    emitMessage(payload: unknown): void {
        const data = JSON.stringify(payload);
        for (const fn of this.listeners.message ?? []) {
            fn({ data });
        }
    }

    emitClose(): void {
        for (const fn of this.listeners.close ?? []) {
            fn({ code: 1000, reason: "closed" });
        }
    }
}

describe("railway-infra", () => {
    beforeEach(() => {
        resetRailwayInfraCacheForTest();
    });

    test("returns unconfigured snapshot when required Railway IDs are missing", async () => {
        const snap = await fetchRailwayInfraSnapshot({ RAILWAY_API_TOKEN: "only-token" });
        expect(snap.configured).toBe(false);
        expect(snap.available).toBe(false);
    });

    test("strips all environment variable values and isolates variables Not Authorized errors", async () => {
        const fetchImpl: FetchLike = async (_url, init) => {
            const body = JSON.parse(String(init?.body)) as { query: string };
            if (body.query.includes("RailwayInfraCore")) {
                return new Response(
                    JSON.stringify({
                        data: {
                            serviceInstance: {
                                id: "si-1",
                                serviceName: "voicett",
                                region: "asia-southeast1-eqsg3a",
                                builder: "NIXPACKS",
                                dockerfilePath: "Dockerfile",
                                healthcheckPath: "/health",
                                healthcheckTimeout: 100,
                                drainingSeconds: 60,
                                overlapSeconds: 0,
                                sleepApplication: false,
                                restartPolicyType: "ON_FAILURE",
                                restartPolicyMaxRetries: 5,
                                usesConfigAsCode: false,
                                watchPatterns: ["cmd/**", "internal/**"],
                                source: { repo: "liria24/voicett", image: null },
                                domains: {
                                    customDomains: [],
                                    serviceDomains: [
                                        {
                                            id: "dom-1",
                                            domain: "voicett.up.railway.app",
                                            targetPort: 8080,
                                            syncStatus: "ACTIVE",
                                        },
                                    ],
                                },
                                latestDeployment: {
                                    id: "dep-active-01",
                                    status: "SUCCESS",
                                    createdAt: "2026-12-25T00:55:00Z",
                                    updatedAt: "2026-12-25T00:56:00Z",
                                    staticUrl: "voicett.up.railway.app",
                                    meta: {
                                        commitHash: "a3f9c21abcdef",
                                        commitMessage: "feat(handoff): tighten drain\n\ndetails",
                                        branch: "main",
                                        secretBuildArg: "MUST_NOT_LEAK_META",
                                        serviceManifest: {
                                            deploy: {
                                                multiRegionConfig: {
                                                    "asia-southeast1-eqsg3a": { numReplicas: 1 },
                                                },
                                            },
                                        },
                                    },
                                    instances: [
                                        {
                                            id: "inst-1",
                                            region: "asia-southeast1-eqsg3a",
                                            status: "RUNNING",
                                        },
                                    ],
                                },
                            },
                            deployments: {
                                edges: [
                                    {
                                        node: {
                                            id: "dep-active-01",
                                            status: "SUCCESS",
                                            createdAt: "2026-12-25T00:55:00Z",
                                            meta: {
                                                commitHash: "a3f9c21abcdef",
                                                commitMessage: "feat(handoff): tighten drain",
                                                branch: "main",
                                            },
                                            instances: [
                                                {
                                                    id: "inst-1",
                                                    region: "asia-southeast1-eqsg3a",
                                                    status: "RUNNING",
                                                },
                                            ],
                                            creator: { name: "liria24" },
                                        },
                                    },
                                ],
                            },
                        },
                    }),
                    { status: 200 },
                );
            }
            if (body.query.includes("RailwayInfraVolume")) {
                return new Response(
                    JSON.stringify({
                        data: {
                            volumeInstance: {
                                id: "vol-1",
                                mountPath: "/data",
                                region: "asia-southeast1-eqsg3a",
                                state: "ATTACHED",
                                currentSizeMB: 256,
                                sizeMB: 1024,
                                volume: { name: "voicett-data" },
                            },
                        },
                    }),
                    { status: 200 },
                );
            }
            if (body.query.includes("RailwayInfraVariables")) {
                return new Response(
                    JSON.stringify({
                        data: {
                            variables: {
                                DISCORD_TOKEN: "SUPER_SECRET_DISCORD_TOKEN_999",
                                DATA_DIR: "/data",
                                RAILWAY_RUN_UID: "0",
                            },
                        },
                    }),
                    { status: 200 },
                );
            }
            return new Response(JSON.stringify({ data: {} }), { status: 200 });
        };

        const snap = await fetchRailwayInfraSnapshot(TEST_ENV, { fetchImpl });
        const serialized = JSON.stringify(snap);

        expect(snap.configured).toBe(true);
        expect(snap.available).toBe(true);
        expect(snap.service?.configured_replicas).toBe(1);
        expect(snap.service?.running_instances).toHaveLength(1);
        expect(snap.deployments[0]?.commit_url).toBe(
            "https://github.com/liria24/voicett/commit/a3f9c21abcdef",
        );
        expect(snap.volume?.mount_path).toBe("/data");
        expect(snap.env_keys.available).toBe(true);
        expect(snap.env_keys.keys).toEqual(["DATA_DIR", "DISCORD_TOKEN", "RAILWAY_RUN_UID"]);

        // Critical security invariants: ZERO secret values or non-allowlisted meta fields.
        expect(serialized).not.toContain("SUPER_SECRET_DISCORD_TOKEN_999");
        expect(serialized).not.toContain("MUST_NOT_LEAK_META");

        // Isolated Not Authorized on `variables` must NOT wipe out core service/deployments.
        resetRailwayInfraCacheForTest();
        const restrictedFetch: FetchLike = async (url, init) => {
            const body = JSON.parse(String(init?.body)) as { query: string };
            if (body.query.includes("RailwayInfraVariables")) {
                return new Response(
                    JSON.stringify({ data: null, errors: [{ message: "Not Authorized" }] }),
                    { status: 200 },
                );
            }
            return fetchImpl(url, init);
        };
        const degraded = await fetchRailwayInfraSnapshot(TEST_ENV, { fetchImpl: restrictedFetch });
        expect(degraded.available).toBe(true);
        expect(degraded.service?.service_name).toBe("voicett");
        expect(degraded.deployments).toHaveLength(1);
        expect(degraded.env_keys.available).toBe(false);
        expect(degraded.env_keys.error).toContain("token scope");
    });

    test("verifyRailwayDeploymentOwnership prevents cross-project and cross-env IDOR and surfaces GraphQL errors as error", async () => {
        const fetchImpl: FetchLike = async (_url, init) => {
            const body = JSON.parse(String(init?.body)) as { variables?: { id?: string } };
            if (body.variables?.id === "dep-owned-01") {
                return new Response(
                    JSON.stringify({
                        data: {
                            deployment: {
                                id: "dep-owned-01",
                                projectId: "proj-1",
                                environmentId: "env-1",
                                serviceId: "svc-1",
                            },
                        },
                    }),
                    { status: 200 },
                );
            }
            if (body.variables?.id === "dep-other-env-01") {
                return new Response(
                    JSON.stringify({
                        data: {
                            deployment: {
                                id: "dep-other-env-01",
                                projectId: "proj-1",
                                environmentId: "env-staging",
                                serviceId: "svc-1",
                            },
                        },
                    }),
                    { status: 200 },
                );
            }
            if (body.variables?.id === "dep-rate-limited") {
                return new Response(
                    JSON.stringify({
                        data: null,
                        errors: [{ message: "Rate limit exceeded" }],
                    }),
                    { status: 200 },
                );
            }
            return new Response(
                JSON.stringify({
                    data: {
                        deployment: {
                            id: "dep-foreign-01",
                            projectId: "proj-other",
                            environmentId: "env-other",
                            serviceId: "svc-other",
                        },
                    },
                }),
                { status: 200 },
            );
        };

        expect(
            await verifyRailwayDeploymentOwnership(TEST_ENV, "dep-owned-01", { fetchImpl }),
        ).toEqual({ ok: true });
        expect(
            await verifyRailwayDeploymentOwnership(TEST_ENV, "dep-other-env-01", { fetchImpl }),
        ).toEqual({ ok: false, reason: "forbidden" });
        expect(
            await verifyRailwayDeploymentOwnership(TEST_ENV, "dep-foreign-01", { fetchImpl }),
        ).toEqual({ ok: false, reason: "forbidden" });
        expect(
            await verifyRailwayDeploymentOwnership(TEST_ENV, "dep-rate-limited", { fetchImpl }),
        ).toEqual({ ok: false, reason: "error" });
    });

    test("fetchRailwayLogsSnapshot sends exact query variants for runtime and http logs", async () => {
        const seenQueries: Array<{ query: string; variables: Record<string, unknown> }> = [];
        const fetchImpl: FetchLike = async (_url, init) => {
            const parsed = JSON.parse(String(init?.body)) as {
                query: string;
                variables: Record<string, unknown>;
            };
            seenQueries.push(parsed);
            if (parsed.query.includes("RailwayHttpLogs")) {
                return new Response(
                    JSON.stringify({
                        data: {
                            httpLogs: [
                                {
                                    timestamp: "2026-12-25T01:05:00.000Z",
                                    requestId: "req-1",
                                    method: "GET",
                                    path: "/health",
                                    httpStatus: 200,
                                    totalDuration: 1.5,
                                },
                            ],
                        },
                    }),
                    { status: 200 },
                );
            }
            return new Response(
                JSON.stringify({
                    data: {
                        deploymentLogs: [
                            {
                                timestamp: "2026-12-25T01:02:00.000Z",
                                message: "ready",
                                severity: "info",
                                attributes: [{ key: "mode", value: '"resume"' }],
                            },
                        ],
                    },
                }),
                { status: 200 },
            );
        };

        const runtimeRes = await fetchRailwayLogsSnapshot(TEST_ENV, {
            deploymentId: "dep-active-01",
            type: "runtime",
            limit: 100,
            startDate: "2026-12-25T01:00:00.000Z",
            fetchImpl,
        });
        expect(runtimeRes.entries).toHaveLength(1);
        expect(runtimeRes.cursor).toBe("2026-12-25T01:02:00.000Z");
        expect(seenQueries[0]?.variables).toMatchObject({
            deploymentId: "dep-active-01",
            limit: 100,
            startDate: "2026-12-25T01:00:00.000Z",
        });

        const httpRes = await fetchRailwayLogsSnapshot(TEST_ENV, {
            deploymentId: "dep-active-01",
            type: "http",
            limit: 50,
            afterDate: "2026-12-25T01:00:00.000Z",
            fetchImpl,
        });
        expect(httpRes.http_entries).toHaveLength(1);
        expect(seenQueries[1]?.variables).toMatchObject({
            deploymentId: "dep-active-01",
            limit: 50,
            afterDate: "2026-12-25T01:00:00.000Z",
        });
    });

    test("createRailwayLogSseResponse returns 502 poll fallback when handshake fails", async () => {
        const res = await createRailwayLogSseResponse(TEST_ENV, {
            deploymentId: "dep-active-01",
            type: "runtime",
            connectWebSocket: async () => {
                throw new Error("boom");
            },
        });
        expect(res.status).toBe(502);
        const body = await res.json<{ error: string; fallback: string }>();
        expect(body.fallback).toBe("poll");
    });

    test("createRailwayLogSseResponse bridges graphql-transport-ws array next frames, ping/pong, since dedup, and abort cleanup", async () => {
        const mockWs = new MockRailwayWebSocket();
        mockWs.onSend = (data) => {
            if (data.includes('"type":"connection_init"')) {
                queueMicrotask(() => {
                    mockWs.emitMessage({ type: "connection_ack" });
                });
            }
        };
        const abortController = new AbortController();

        const responsePromise = createRailwayLogSseResponse(TEST_ENV, {
            deploymentId: "dep-active-01",
            type: "runtime",
            since: "2026-12-25T01:00:05.000Z",
            requestSignal: abortController.signal,
            connectWebSocket: async () => mockWs,
            heartbeatMs: 60_000,
            wsPingIntervalMs: 60_000,
            maxLifetimeMs: 60_000,
        });

        const res = await responsePromise;
        expect(res.status).toBe(200);
        expect(res.headers.get("content-type")).toContain("text/event-stream");
        expect(res.headers.get("content-encoding")).toBe("identity");
        expect(res.headers.get("x-accel-buffering")).toBe("no");

        const reader = res.body!.getReader();
        const decoder = new TextDecoder();

        const firstChunk = await reader.read();
        const readyText = decoder.decode(firstChunk.value);
        expect(readyText).toContain("event: ready");

        // Verify subscription variables do NOT include unsupported startDate.
        const subscribeFrame = JSON.parse(mockWs.sent[1] ?? "{}") as {
            type: string;
            payload: { variables: Record<string, unknown> };
        };
        expect(subscribeFrame.type).toBe("subscribe");
        expect(subscribeFrame.payload.variables).not.toHaveProperty("startDate");
        expect(subscribeFrame.payload.variables.limit).toBe(50);

        // Upstream ping must be answered with pong.
        mockWs.emitMessage({ type: "ping" });
        expect(mockWs.sent.some((m) => m.includes('"type":"pong"'))).toBe(true);

        // Emit array batch with one stale entry (< since) and one new entry.
        mockWs.emitMessage({
            id: "1",
            type: "next",
            payload: {
                data: {
                    deploymentLogs: [
                        {
                            timestamp: "2026-12-25T01:00:01.000Z",
                            message: "stale",
                            severity: "info",
                            attributes: [],
                        },
                        {
                            timestamp: "2026-12-25T01:00:06.000Z",
                            message: "fresh Bearer secretTokenValue1234567890",
                            severity: "warn",
                            attributes: [],
                        },
                    ],
                },
            },
        });

        const logChunk = await reader.read();
        const logText = decoder.decode(logChunk.value);
        expect(logText).toContain("event: logs");
        expect(logText).not.toContain("stale");
        expect(logText).toContain("fresh Bearer [REDACTED]");
        expect(logText).not.toContain("secretTokenValue1234567890");

        // Abort cleans up upstream WebSocket cleanly.
        abortController.abort();
        expect(mockWs.closed).toBe(true);
        expect(mockWs.sent.some((m) => m.includes('"type":"complete"'))).toBe(true);
    });

    test("createRailwayLogSseResponse short-circuits on pre-aborted signal and emits error event on upstream subscription error", async () => {
        const preAborted = new AbortController();
        preAborted.abort();
        let connected = false;
        const abortedRes = await createRailwayLogSseResponse(TEST_ENV, {
            deploymentId: "dep-active-01",
            type: "runtime",
            requestSignal: preAborted.signal,
            connectWebSocket: async () => {
                connected = true;
                return new MockRailwayWebSocket();
            },
        });
        expect(connected).toBe(false);
        expect(abortedRes.status).toBe(499);

        const errWs = new MockRailwayWebSocket();
        errWs.onSend = (data) => {
            if (data.includes('"type":"connection_init"')) {
                queueMicrotask(() => errWs.emitMessage({ type: "connection_ack" }));
            } else if (data.includes('"type":"subscribe"')) {
                queueMicrotask(() => errWs.emitMessage({ id: "1", type: "error", payload: [] }));
            }
        };
        const errRes = await createRailwayLogSseResponse(TEST_ENV, {
            deploymentId: "dep-active-01",
            type: "runtime",
            connectWebSocket: async () => errWs,
            heartbeatMs: 60_000,
            wsPingIntervalMs: 60_000,
            maxLifetimeMs: 60_000,
        });
        const text = await errRes.text();
        expect(text).toContain("event: ready");
        expect(text).toContain("event: error");
        expect(text).toContain('"fallback":"poll"');
    });
});
