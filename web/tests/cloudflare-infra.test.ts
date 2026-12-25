import { beforeEach, describe, expect, test } from "vitest";

import { resetCloudflareCacheForTest } from "../server/utils/cloudflare-client";
import type { EnvRecord } from "../server/utils/env";
import {
    fetchCloudflareInfraSnapshot,
    resetCloudflareInfraCacheForTest,
} from "../server/utils/infra/cloudflare-infra";
import type { FetchLike } from "../server/utils/voicett-client";

const TEST_ENV: EnvRecord = {
    CLOUDFLARE_API_TOKEN: "cf-test-token",
    CLOUDFLARE_ACCOUNT_ID: "acc-1",
    CLOUDFLARE_WORKERS_SCRIPT_NAME: "voicett-web",
    VOICETT_API_BASE_URL: "https://core.example.com",
    RAILWAY_API_TOKEN: "rw-tok",
    RAILWAY_PROJECT_ID: "proj-1",
};

describe("cloudflare-infra", () => {
    beforeEach(() => {
        resetCloudflareCacheForTest();
        resetCloudflareInfraCacheForTest();
    });

    test("strips plain_text and secret binding values while keeping safe structural metadata", async () => {
        const fetchImpl: FetchLike = async (url) => {
            const urlStr = String(url);
            if (urlStr.includes("/graphql")) {
                return new Response(
                    JSON.stringify({
                        data: {
                            viewer: {
                                accounts: [
                                    {
                                        workersTotals: [
                                            {
                                                sum: {
                                                    requests: 1200,
                                                    errors: 1,
                                                    subrequests: 400,
                                                },
                                                quantiles: { cpuTimeP50: 2500, cpuTimeP99: 11000 },
                                            },
                                        ],
                                        d1Analytics: [
                                            {
                                                sum: {
                                                    readQueries: 500,
                                                    writeQueries: 20,
                                                    rowsRead: 1000,
                                                    rowsWritten: 30,
                                                },
                                            },
                                        ],
                                        d1Storage: [
                                            {
                                                dimensions: { date: "2026-12-25" },
                                                max: { databaseSizeBytes: 1048576 },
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
            if (urlStr.endsWith("/deployments")) {
                return new Response(
                    JSON.stringify({
                        result: {
                            deployments: [
                                {
                                    id: "cf-dep-1",
                                    created_on: "2026-12-25T00:40:00Z",
                                    source: "api",
                                    annotations: { "workers/triggered_by": "deployment" },
                                    versions: [{ version_id: "ver-12345678", percentage: 100 }],
                                },
                            ],
                        },
                    }),
                    { status: 200 },
                );
            }
            if (urlStr.endsWith("/settings")) {
                return new Response(
                    JSON.stringify({
                        result: {
                            compatibility_date: "2026-12-24",
                            compatibility_flags: ["nodejs_compat"],
                            placement: { mode: "smart" },
                            bindings: [
                                {
                                    name: "DB",
                                    type: "d1",
                                    id: "db-123",
                                },
                                {
                                    name: "VOICETT_OIDC",
                                    type: "oidc_token",
                                    audience: "https://voicett-api.internal",
                                },
                                {
                                    name: "SENSITIVE_PLAIN_VAR",
                                    type: "plain_text",
                                    text: "NEVER_EXPOSE_THIS_INLINE_VALUE",
                                },
                                {
                                    name: "SECRET_VAR",
                                    type: "secret_text",
                                    text: "NEVER_EXPOSE_SECRET_VALUE",
                                },
                            ],
                        },
                    }),
                    { status: 200 },
                );
            }
            if (urlStr.endsWith("/schedules")) {
                return new Response(
                    JSON.stringify({
                        result: {
                            schedules: [{ cron: "* * * * *" }],
                        },
                    }),
                    { status: 200 },
                );
            }
            return new Response(null, { status: 404 });
        };

        const snap = await fetchCloudflareInfraSnapshot(TEST_ENV, { fetchImpl });
        const serialized = JSON.stringify(snap);

        expect(snap.configured).toBe(true);
        expect(snap.settings_available).toBe(true);
        expect(snap.compatibility_date).toBe("2026-12-24");
        expect(snap.placement_mode).toBe("smart");
        expect(snap.cron_schedules).toEqual(["* * * * *"]);
        expect(snap.bindings).toEqual([
            { name: "DB", type: "d1", detail: "D1 SQLite" },
            { name: "SECRET_VAR", type: "secret_text" },
            { name: "SENSITIVE_PLAIN_VAR", type: "plain_text" },
            { name: "VOICETT_OIDC", type: "oidc_token", detail: "https://voicett-api.internal" },
        ]);

        // Critical security invariants: ZERO binding values or tokens leak.
        expect(serialized).not.toContain("NEVER_EXPOSE_THIS_INLINE_VALUE");
        expect(serialized).not.toContain("NEVER_EXPOSE_SECRET_VALUE");
        expect(serialized).not.toContain("cf-test-token");
        expect(serialized).not.toContain("rw-tok");
    });

    test("degrades gracefully when /settings returns 403", async () => {
        const fetchImpl: FetchLike = async (url) => {
            const urlStr = String(url);
            if (urlStr.includes("/graphql")) {
                return new Response(JSON.stringify({ data: { viewer: { accounts: [{}] } } }), {
                    status: 200,
                });
            }
            if (urlStr.endsWith("/deployments")) {
                return new Response(JSON.stringify({ result: { deployments: [] } }), {
                    status: 200,
                });
            }
            return new Response(null, { status: 403 });
        };

        const snap = await fetchCloudflareInfraSnapshot(TEST_ENV, { fetchImpl });
        expect(snap.configured).toBe(true);
        expect(snap.settings_available).toBe(false);
        expect(snap.settings_error).toContain("Workers Scripts Read");
        expect(snap.integrations.find((i) => i.id === "railway_api")?.detail).toBe("Billing only");
    });

    test("surfaces settings_error on transient /settings network failures", async () => {
        const fetchImpl: FetchLike = async (url) => {
            const urlStr = String(url);
            if (urlStr.includes("/graphql")) {
                return new Response(JSON.stringify({ data: { viewer: { accounts: [{}] } } }), {
                    status: 200,
                });
            }
            if (urlStr.endsWith("/deployments")) {
                return new Response(JSON.stringify({ result: { deployments: [] } }), {
                    status: 200,
                });
            }
            throw new Error("network timeout");
        };

        const snap = await fetchCloudflareInfraSnapshot(TEST_ENV, { fetchImpl });
        expect(snap.settings_available).toBe(false);
        expect(snap.settings_error).toBe("Worker settings query failed.");
    });
});
