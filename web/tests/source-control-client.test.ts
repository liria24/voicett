import type { DatabaseSync } from "node:sqlite";

import { fake } from "forges/fake";
import { beforeEach, describe, expect, test } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import {
    readSwrCache,
    scheduleSwrRevalidation,
    writeSwrCache,
} from "../server/utils/source-control-cache";
import {
    createConditionalGitHubRestFetch,
    createGitHubUserAgentFetch,
    createRepositoryIssue,
    createSourceControlProvider,
    DEFAULT_SOURCE_CONTROL_REPOS,
    fetchSourceControlSnapshot,
    filterSourceControlSnapshot,
    getCachedInstallationTokenForId,
    normalizePrivateKeyPem,
    readCachedSourceControlSnapshot,
    resetSourceControlCacheForTest,
    resolveInstallationIdForRepo,
    resolveSourceControlConfig,
    SOURCE_CONTROL_CACHE_TTL_MS,
    SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS,
    SOURCE_CONTROL_USER_AGENT,
    SourceControlError,
} from "../server/utils/source-control-client";
import { openMigratedTestD1 } from "./helpers/sqlite-d1";
import type { SqliteTestD1 } from "./helpers/sqlite-d1";
import { getTestRsaPkcs8Pem } from "./helpers/test-crypto";

function createTestEnv(overrides?: EnvRecord): EnvRecord {
    return {
        FORGES_GITHUB_APP_ID: "123456",
        FORGES_GITHUB_PRIVATE_KEY: String.raw`-----BEGIN PRIVATE KEY-----\nMIIBVQIBADANBgkqhkiG9w0BAQEFAASCAT8wggE7AgEAAkEA\n-----END PRIVATE KEY-----`,
        FORGES_GITHUB_INSTALLATION_ID: "987654",
        FORGES_GITHUB_REPOS: "liria24/voicett",
        ...overrides,
    };
}

function createMockD1(): {
    db: SqliteTestD1;
    sqlite: DatabaseSync;
    rows: { readonly size: number; has(key: string): boolean };
} {
    const { sqlite, db } = openMigratedTestD1();
    const rows = {
        get size(): number {
            const row = sqlite.prepare(`SELECT COUNT(*) AS cnt FROM source_control_cache`).get() as
                | { cnt: number }
                | undefined;
            return Number(row?.cnt ?? 0);
        },
        has(key: string): boolean {
            const row = sqlite
                .prepare(`SELECT 1 AS ok FROM source_control_cache WHERE cache_key = ? LIMIT 1`)
                .get(key);
            return row !== null && row !== undefined;
        },
    };
    return { db, sqlite, rows };
}

const generateTestRsaPkcs8Pem = getTestRsaPkcs8Pem;

describe("Source Control config, multi-repo GraphQL, and 3-tier SWR cache", () => {
    beforeEach(() => {
        resetSourceControlCacheForTest();
    });

    test("defaults to liria24/voicett, liry24/voicevox-go, and liry24/voicevox_core", () => {
        const cfg = resolveSourceControlConfig({
            FORGES_GITHUB_APP_ID: "123456",
            FORGES_GITHUB_PRIVATE_KEY:
                "-----BEGIN PRIVATE KEY-----\nMIIBVQIBADANBgkqhkiG9w0BAQEFAASCAT8wggE7AgEAAkEA\n-----END PRIVATE KEY-----",
            FORGES_GITHUB_INSTALLATION_ID: "987654",
        });
        expect(cfg.configured).toBe(true);
        expect(cfg.repoFullName).toBe("liria24/voicett");
        expect(cfg.repos.map((r) => r.fullName)).toEqual([...DEFAULT_SOURCE_CONTROL_REPOS]);
    });

    test("reports missing GitHub App environment variables cleanly", () => {
        const cfg = resolveSourceControlConfig({});
        expect(cfg.configured).toBe(false);
        expect(cfg.missingEnv).toEqual([
            "FORGES_GITHUB_APP_ID",
            "FORGES_GITHUB_PRIVATE_KEY",
            "FORGES_GITHUB_INSTALLATION_ID",
        ]);
        expect(cfg.repoFullName).toBe("liria24/voicett");
    });

    test("parses valid Org GitHub App config and normalizes escaped PEM newlines", () => {
        const cfg = resolveSourceControlConfig(createTestEnv({ FORGES_GITHUB_READ_ONLY: "true" }));
        expect(cfg.configured).toBe(true);
        expect(cfg.appId).toBe(123456);
        expect(cfg.installationId).toBe(987654);
        expect(cfg.readOnly).toBe(true);
        expect(cfg.privateKey?.includes("\n")).toBe(true);
        expect(cfg.privateKey?.includes(String.raw`\n`)).toBe(false);
        expect(
            normalizePrivateKeyPem(
                String.raw`"-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----"`,
            ),
        ).toBe("-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----");
    });

    test("rejects non-integer IDs and invalid repo slugs cleanly", () => {
        const badId = resolveSourceControlConfig(createTestEnv({ FORGES_GITHUB_APP_ID: "abc" }));
        expect(badId.configured).toBe(false);

        const badRepo = resolveSourceControlConfig(
            createTestEnv({ FORGES_GITHUB_REPO: "not-a-slug" }),
        );
        expect(badRepo.configured).toBe(false);

        const badList = resolveSourceControlConfig(
            createTestEnv({ FORGES_GITHUB_REPOS: "liria24/voicett,invalid-entry" }),
        );
        expect(badList.configured).toBe(false);
    });

    test("returns unconfigured snapshot cleanly without credentials", async () => {
        const snap = await fetchSourceControlSnapshot({});
        expect(snap.configured).toBe(false);
        expect(snap.available).toBe(false);
        expect(snap.can_write).toBe(false);
        expect(snap.missing_env).toContain("FORGES_GITHUB_APP_ID");
        expect(snap.repos.length).toBe(3);
    });

    test("fetches PRs, Issues, Dependency PRs, CI runs, and Security Alerts across multiple repos via GraphQL + REST", async () => {
        const pem = await generateTestRsaPkcs8Pem();
        const env = createTestEnv({
            FORGES_GITHUB_PRIVATE_KEY: pem,
            FORGES_GITHUB_REPOS: "liria24/voicett,liry24/voicevox-go",
        });

        const mockFetch = async (
            input: string | URL | Request,
            init?: RequestInit,
        ): Promise<Response> => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url.includes("/repos/liry24/voicevox-go/installation")) {
                return new Response(JSON.stringify({ id: 222222 }), { status: 200 });
            }
            if (url.includes("/app/installations/987654/access_tokens")) {
                return new Response(
                    JSON.stringify({ token: "ghs_liria24", expires_at: "2026-12-23T14:00:00Z" }),
                    { status: 201 },
                );
            }
            if (url.includes("/app/installations/222222/access_tokens")) {
                return new Response(
                    JSON.stringify({ token: "ghs_liry24", expires_at: "2026-12-23T14:00:00Z" }),
                    { status: 201 },
                );
            }
            if (url === "https://api.github.com/graphql") {
                const auth = new Headers(init?.headers).get("authorization");
                if (auth === "Bearer ghs_liria24") {
                    return new Response(
                        JSON.stringify({
                            data: {
                                r0: {
                                    nameWithOwner: "liria24/voicett",
                                    url: "https://github.com/liria24/voicett",
                                    visibility: "PUBLIC",
                                    defaultBranchRef: { name: "main" },
                                    openIssues: { totalCount: 1 },
                                    pullRequests: {
                                        nodes: [
                                            {
                                                number: 18,
                                                title: "Bump drizzle-orm from 1.0.0-rc.5 to 1.0.0-rc.6",
                                                state: "OPEN",
                                                isDraft: false,
                                                url: "https://github.com/liria24/voicett/pull/18",
                                                author: { login: "dependabot[bot]" },
                                                labels: { nodes: [{ name: "dependencies" }] },
                                                reviews: { nodes: [] },
                                                commits: {
                                                    nodes: [
                                                        {
                                                            commit: {
                                                                statusCheckRollup: {
                                                                    state: "SUCCESS",
                                                                    contexts: { totalCount: 1 },
                                                                },
                                                            },
                                                        },
                                                    ],
                                                },
                                            },
                                        ],
                                    },
                                    issues: {
                                        nodes: [
                                            {
                                                number: 20,
                                                title: "Voice glitch on reconnect",
                                                state: "OPEN",
                                                url: "https://github.com/liria24/voicett/issues/20",
                                                labels: { nodes: [{ name: "bug" }] },
                                            },
                                        ],
                                    },
                                    vulnerabilityAlerts: {
                                        nodes: [
                                            {
                                                id: "VA_1",
                                                number: 1,
                                                createdAt: "2026-12-23T11:00:00Z",
                                                securityVulnerability: {
                                                    severity: "HIGH",
                                                    firstPatchedVersion: { identifier: "2.0.1" },
                                                    package: { name: "foo", ecosystem: "NPM" },
                                                    advisory: {
                                                        ghsaId: "GHSA-aaaa-bbbb-cccc",
                                                        summary: "Prototype pollution in foo",
                                                        identifiers: [
                                                            {
                                                                type: "GHSA",
                                                                value: "GHSA-aaaa-bbbb-cccc",
                                                            },
                                                        ],
                                                    },
                                                },
                                            },
                                        ],
                                    },
                                },
                            },
                        }),
                        { status: 200 },
                    );
                }
                return new Response(
                    JSON.stringify({
                        data: {
                            r0: {
                                nameWithOwner: "liry24/voicevox-go",
                                url: "https://github.com/liry24/voicevox-go",
                                visibility: "PUBLIC",
                                defaultBranchRef: { name: "main" },
                                openIssues: { totalCount: 0 },
                                pullRequests: {
                                    nodes: [
                                        {
                                            number: 4,
                                            title: "Optimize ONNX session reuse",
                                            state: "OPEN",
                                            isDraft: true,
                                            url: "https://github.com/liry24/voicevox-go/pull/4",
                                            author: { login: "liry24" },
                                            labels: { nodes: [] },
                                            reviews: { nodes: [] },
                                            commits: {
                                                nodes: [
                                                    {
                                                        commit: {
                                                            statusCheckRollup: {
                                                                state: "FAILURE",
                                                                contexts: { totalCount: 1 },
                                                            },
                                                        },
                                                    },
                                                ],
                                            },
                                        },
                                    ],
                                },
                                issues: { nodes: [] },
                                vulnerabilityAlerts: { nodes: [] },
                            },
                        },
                    }),
                    { status: 200 },
                );
            }
            if (url.includes("/repos/liria24/voicett/actions/runs")) {
                return new Response(
                    JSON.stringify({
                        workflow_runs: [
                            {
                                id: 1001,
                                name: "CI",
                                head_branch: "main",
                                head_sha: "abcdef1234567890",
                                status: "completed",
                                conclusion: "success",
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }
            if (url.includes("/repos/liry24/voicevox-go/code-scanning/alerts")) {
                return new Response(
                    JSON.stringify([
                        {
                            number: 7,
                            state: "open",
                            rule: {
                                security_severity_level: "critical",
                                description: "Potential unsafe pointer",
                            },
                            html_url:
                                "https://github.com/liry24/voicevox-go/security/code-scanning/7",
                            created_at: "2026-12-23T11:30:00Z",
                        },
                    ]),
                    { status: 200 },
                );
            }
            if (url.includes("/actions/runs")) {
                return new Response(JSON.stringify({ workflow_runs: [] }), { status: 200 });
            }
            return new Response(JSON.stringify({ message: "not enabled" }), { status: 404 });
        };

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const snap = await fetchSourceControlSnapshot(env, {
            state: "open",
            nowMs,
            fetchImpl: mockFetch,
        });

        expect(snap.configured).toBe(true);
        expect(snap.available).toBe(true);
        expect(snap.can_write).toBe(true);
        expect(snap.cached).toBe(false);
        expect(snap.repos.length).toBe(2);
        expect(snap.pull_requests.length).toBe(2);
        expect(snap.pull_requests.some((p) => p.repo === "liry24/voicevox-go")).toBe(true);
        expect(snap.issues.length).toBe(1);
        expect(snap.dependency_prs.length).toBe(1);
        expect(snap.ci_runs.length).toBe(1);
        expect(snap.security_alerts.length).toBe(2);
        expect(snap.security_alerts[0]?.severity).toBe("critical");
        expect(snap.security_alerts[0]?.repo).toBe("liry24/voicevox-go");

        // Second call within 2 minutes hits isolate cache
        const cached = await fetchSourceControlSnapshot(env, {
            state: "open",
            nowMs: nowMs + 30_000,
            fetchImpl: mockFetch,
        });
        expect(cached.cached).toBe(true);
    });

    test("resolves per-owner installation IDs, batches GraphQL per owner, caches unavailable scanners, and serves D1 SWR cache", async () => {
        const pem = await generateTestRsaPkcs8Pem();
        const { db } = createMockD1();
        const env: EnvRecord = {
            FORGES_GITHUB_APP_ID: "6361919",
            FORGES_GITHUB_PRIVATE_KEY: pem,
            FORGES_GITHUB_INSTALLATION_ID: "196536189",
            FORGES_GITHUB_REPOS: "liria24/voicett,liry24/voicevox-go,liry24/voicevox_core",
            DB: db,
        };

        let graphqlCalls = 0;
        let installLookupCalls = 0;
        let codeScanCalls = 0;

        const mockFetch = async (
            input: string | URL | Request,
            init?: RequestInit,
        ): Promise<Response> => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;

            if (url.includes("/repos/liry24/voicevox-go/installation")) {
                installLookupCalls++;
                return new Response(JSON.stringify({ id: 222222 }), { status: 200 });
            }
            if (url.includes("/app/installations/196536189/access_tokens")) {
                return new Response(
                    JSON.stringify({ token: "ghs_liria24", expires_at: "2026-12-23T14:00:00Z" }),
                    { status: 201 },
                );
            }
            if (url.includes("/app/installations/222222/access_tokens")) {
                return new Response(
                    JSON.stringify({ token: "ghs_liry24", expires_at: "2026-12-23T14:00:00Z" }),
                    { status: 201 },
                );
            }
            if (url === "https://api.github.com/graphql") {
                graphqlCalls++;
                const auth = new Headers(init?.headers).get("authorization");
                if (auth === "Bearer ghs_liria24") {
                    return new Response(
                        JSON.stringify({
                            data: {
                                rateLimit: {
                                    remaining: 4950,
                                    limit: 5000,
                                    resetAt: "2026-12-23T13:00:00Z",
                                },
                                r0: {
                                    nameWithOwner: "liria24/voicett",
                                    url: "https://github.com/liria24/voicett",
                                    visibility: "PUBLIC",
                                    defaultBranchRef: { name: "main" },
                                    openIssues: { totalCount: 1 },
                                    pullRequests: {
                                        nodes: [
                                            {
                                                number: 23,
                                                title: "Nuxt 5 alpha.1",
                                                state: "OPEN",
                                                isDraft: false,
                                                url: "https://github.com/liria24/voicett/pull/23",
                                                createdAt: "2026-12-23T10:00:00Z",
                                                updatedAt: "2026-12-23T11:00:00Z",
                                                headRefName: "liry24/main-2",
                                                baseRefName: "main",
                                                author: { login: "liry24" },
                                                comments: { totalCount: 1 },
                                                labels: { nodes: [] },
                                                reviews: { nodes: [] },
                                                commits: {
                                                    nodes: [
                                                        {
                                                            commit: {
                                                                statusCheckRollup: {
                                                                    state: "SUCCESS",
                                                                    contexts: { totalCount: 3 },
                                                                },
                                                            },
                                                        },
                                                    ],
                                                },
                                            },
                                        ],
                                    },
                                    issues: { nodes: [] },
                                    vulnerabilityAlerts: { nodes: [] },
                                },
                            },
                        }),
                        { status: 200 },
                    );
                }
                return new Response(
                    JSON.stringify({
                        data: {
                            rateLimit: {
                                remaining: 4940,
                                limit: 5000,
                                resetAt: "2026-12-23T13:00:00Z",
                            },
                            r0: {
                                nameWithOwner: "liry24/voicevox-go",
                                url: "https://github.com/liry24/voicevox-go",
                                visibility: "PUBLIC",
                                defaultBranchRef: { name: "main" },
                                openIssues: { totalCount: 0 },
                                pullRequests: { nodes: [] },
                                issues: { nodes: [] },
                                vulnerabilityAlerts: { nodes: [] },
                            },
                            r1: {
                                nameWithOwner: "liry24/voicevox_core",
                                url: "https://github.com/liry24/voicevox_core",
                                visibility: "PUBLIC",
                                defaultBranchRef: { name: "main" },
                                openIssues: { totalCount: 2 },
                                pullRequests: { nodes: [] },
                                issues: {
                                    nodes: [
                                        {
                                            number: 5,
                                            title: "Update ONNX runtime",
                                            state: "OPEN",
                                            url: "https://github.com/liry24/voicevox_core/issues/5",
                                            createdAt: "2026-12-22T00:00:00Z",
                                            updatedAt: "2026-12-23T09:00:00Z",
                                            author: { login: "liry24" },
                                            comments: { totalCount: 0 },
                                            labels: {
                                                nodes: [{ name: "enhancement", color: "a2eeef" }],
                                            },
                                        },
                                    ],
                                },
                                vulnerabilityAlerts: { nodes: [] },
                            },
                        },
                    }),
                    { status: 200 },
                );
            }
            if (url.includes("/actions/runs")) {
                return new Response(
                    JSON.stringify({
                        workflow_runs: [
                            {
                                id: 9001,
                                name: "CI",
                                head_branch: "main",
                                head_sha: "1234567890abcdef",
                                status: "completed",
                                conclusion: "success",
                                event: "push",
                                html_url: "https://github.com/liria24/voicett/actions/runs/9001",
                                run_started_at: "2026-12-23T11:50:00Z",
                                updated_at: "2026-12-23T11:52:00Z",
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }
            if (url.includes("/code-scanning/alerts")) {
                codeScanCalls++;
                return new Response(JSON.stringify({ message: "not enabled" }), { status: 404 });
            }
            if (url.includes("/secret-scanning/alerts")) {
                return new Response(JSON.stringify({ message: "not enabled" }), { status: 404 });
            }
            return new Response("{}", { status: 404 });
        };

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const snap = await fetchSourceControlSnapshot(env, {
            state: "open",
            nowMs,
            fetchImpl: mockFetch,
        });

        expect(snap.available).toBe(true);
        expect(snap.repos.map((r) => r.full_name)).toEqual([
            "liria24/voicett",
            "liry24/voicevox-go",
            "liry24/voicevox_core",
        ]);
        expect(snap.pull_requests.length).toBe(1);
        expect(snap.pull_requests[0]?.checks?.state).toBe("success");
        expect(snap.issues.length).toBe(1);
        expect(snap.issues[0]?.repo).toBe("liry24/voicevox_core");
        // Only 1 GraphQL POST per owner (liria24 + liry24 = 2 total for 3 repos)
        expect(graphqlCalls).toBe(2);
        // Only 1 installation lookup for liry24 (shared by voicevox-go & voicevox_core)
        expect(installLookupCalls).toBe(1);
        expect(codeScanCalls).toBe(3);

        // Clearing isolate memory still serves cleanly from D1 cache (fast SSR path)
        resetSourceControlCacheForTest();
        const fromD1 = await readCachedSourceControlSnapshot(env, {
            state: "open",
            nowMs: nowMs + 30_000,
        });
        expect(fromD1).not.toBeNull();
        expect(fromD1?.cached).toBe(true);
        expect(fromD1?.stale).toBe(false);
        expect(fromD1?.repos.length).toBe(3);

        // Past TTL (within 24h SWR grace) returns stale snapshot immediately
        const staleHit = await readCachedSourceControlSnapshot(env, {
            state: "open",
            nowMs: nowMs + SOURCE_CONTROL_CACHE_TTL_MS + 60_000,
        });
        expect(staleHit).not.toBeNull();
        expect(staleHit?.stale).toBe(true);
    });

    test("creates an issue via forges and blocks writes in read-only mode", async () => {
        const provider = fake({
            seed: {
                repos: [{ repo: "liria24/voicett", labels: ["bug", "feedback"] }],
            },
        });

        await expect(
            createRepositoryIssue(
                createTestEnv({ FORGES_GITHUB_READ_ONLY: "1" }),
                { title: "Should fail", body: "body" },
                { provider },
            ),
        ).rejects.toBeInstanceOf(SourceControlError);

        const created = await createRepositoryIssue(
            createTestEnv(),
            {
                title: "[Bug] Audio cuts out",
                body: "Details here",
                labels: ["bug", "feedback"],
            },
            { provider },
        );

        expect(created.repo).toBe("liria24/voicett");
        expect(created.number).toBeGreaterThan(0);
        expect(created.title).toBe("[Bug] Audio cuts out");
    });

    test("injects User-Agent header for Cloudflare Workers GitHub API compatibility", async () => {
        const seenUserAgents: Array<string | null> = [];
        const wrapped = createGitHubUserAgentFetch(async (_input, init) => {
            seenUserAgents.push(new Headers(init?.headers).get("user-agent"));
            return new Response("{}", { status: 200 });
        });
        await wrapped("https://api.github.com/repos/liria24/voicett", {
            headers: { Accept: "application/vnd.github+json" },
        });
        expect(seenUserAgents[0]).toBe(SOURCE_CONTROL_USER_AGENT);
    });

    test("caches install-id as public in Edge Cache while keeping install-token strictly isolate-memory-only (WB-H04) and delegates RS256 JWT + User-Agent to @vite-hub/forge", async () => {
        const pem = await generateTestRsaPkcs8Pem();
        const nowMs = Date.now();

        // WB-H04: install-id uses Cache-Control: public; install-token NEVER touches caches.default.
        const edgePuts: Array<{ url: string; cacheControl: string | null }> = [];
        const edgeMatches: string[] = [];
        const mockCache = {
            async match(req: RequestInfo | URL) {
                const url = typeof req === "string" ? req : req instanceof URL ? req.href : req.url;
                edgeMatches.push(url);
                return undefined;
            },
            async put(req: RequestInfo | URL, res: Response) {
                const url = typeof req === "string" ? req : req instanceof URL ? req.href : req.url;
                edgePuts.push({ url, cacheControl: res.headers.get("cache-control") });
            },
            async delete() {
                return true;
            },
        } as unknown as Cache;

        const config = resolveSourceControlConfig({
            FORGES_GITHUB_APP_ID: "123456",
            FORGES_GITHUB_PRIVATE_KEY: pem,
            FORGES_GITHUB_INSTALLATION_ID: "987654",
            FORGES_GITHUB_REPOS: "liria24/voicett,liry24/voicevox-go",
        });

        const captured: { jwt: string | null; ua: string | null } = { jwt: null, ua: null };
        const installId = await resolveInstallationIdForRepo(
            config,
            { owner: "liry24", name: "voicevox-go", fullName: "liry24/voicevox-go" },
            {
                nowMs,
                edgeCache: mockCache,
                fetchImpl: async (_input, init) => {
                    const headers = new Headers(init?.headers);
                    captured.ua = headers.get("user-agent");
                    const auth = headers.get("authorization") ?? "";
                    captured.jwt = auth.startsWith("Bearer ") ? auth.slice(7) : null;
                    return new Response(JSON.stringify({ id: 555555 }), {
                        status: 200,
                        headers: { "content-type": "application/json" },
                    });
                },
            },
        );
        expect(installId).toBe(555555);
        expect(captured.ua).toBe(SOURCE_CONTROL_USER_AGENT);
        expect(captured.jwt).not.toBeNull();
        const payloadPart = captured.jwt!.split(".")[1]!;
        const padded = payloadPart
            .replaceAll("-", "+")
            .replaceAll("_", "/")
            .padEnd(Math.ceil(payloadPart.length / 4) * 4, "=");
        const payload = JSON.parse(atob(padded)) as { iat: number; exp: number; iss: string };
        expect(String(payload.iss)).toBe("123456");
        expect(payload.exp - payload.iat).toBeLessThanOrEqual(600);
        expect(edgePuts.length).toBe(1);
        expect(edgePuts[0]?.url).toContain("/install-id/");
        expect(edgePuts[0]?.cacheControl).toMatch(/^public, max-age=\d+$/);

        // Install globalThis.caches temporarily and confirm install-token makes ZERO match or put calls!
        const globalWithCaches = globalThis as unknown as { caches?: { default?: Cache } };
        const prevCaches = globalWithCaches.caches;
        edgeMatches.length = 0;
        edgePuts.length = 0;
        globalWithCaches.caches = { default: mockCache };
        try {
            const futureExpiry = new Date(Date.now() + 50 * 60 * 1000).toISOString();
            const token = await getCachedInstallationTokenForId(123456, pem, 555555, {
                fetchImpl: async () =>
                    new Response(
                        JSON.stringify({ token: "ghs_secret_token", expires_at: futureExpiry }),
                        { status: 201, headers: { "content-type": "application/json" } },
                    ),
            });
            expect(token).toBe("ghs_secret_token");
            expect(edgeMatches).toEqual([]);
            expect(edgePuts).toEqual([]);
        } finally {
            if (prevCaches === undefined) {
                delete globalWithCaches.caches;
            } else {
                globalWithCaches.caches = prevCaches;
            }
        }
    });

    test("uses @vite-hub/forge conditionalFetch (If-None-Match -> 304 reuse across token rotation) and forgeProvider readOnly/User-Agent", async () => {
        const seenIfNoneMatch: Array<string | null> = [];
        let callCount = 0;
        const baseFetch = async (_input: string | URL | Request, init?: RequestInit) => {
            callCount += 1;
            const headers = new Headers(init?.headers);
            expect(headers.get("user-agent")).toBe(SOURCE_CONTROL_USER_AGENT);
            if (callCount === 1) {
                return new Response(JSON.stringify({ workflow_runs: [{ id: 77 }] }), {
                    status: 200,
                    headers: {
                        "content-type": "application/json",
                        etag: 'W/"runs-v1"',
                    },
                });
            }
            seenIfNoneMatch.push(headers.get("if-none-match"));
            return new Response(null, { status: 304, headers: { etag: 'W/"runs-v1"' } });
        };

        const wrapped = createConditionalGitHubRestFetch(123456, 987654, baseFetch);
        const firstRes = await wrapped(
            "https://api.github.com/repos/liria24/voicett/actions/runs?per_page=10",
            {
                method: "GET",
                headers: {
                    Authorization: "Bearer ghs_token_1",
                    Accept: "application/vnd.github+json",
                },
            },
        );
        expect(firstRes.status).toBe(200);
        expect(await firstRes.json()).toEqual({ workflow_runs: [{ id: 77 }] });

        // Rotated token on the same App installation identity reuses the cached ETag and 304 body!
        const secondRes = await wrapped(
            "https://api.github.com/repos/liria24/voicett/actions/runs?per_page=10",
            {
                method: "GET",
                headers: {
                    Authorization: "Bearer ghs_token_2",
                    Accept: "application/vnd.github+json",
                },
            },
        );
        expect(seenIfNoneMatch[0]).toBe('W/"runs-v1"');
        expect(secondRes.status).toBe(200);
        expect(await secondRes.json()).toEqual({ workflow_runs: [{ id: 77 }] });

        // Verify createSourceControlProvider sets User-Agent & enforces readOnly via @vite-hub/forge.
        const pem = await generateTestRsaPkcs8Pem();
        const futureExpiry = new Date(Date.now() + 50 * 60 * 1000).toISOString();
        const seenUserAgents: string[] = [];
        const provider = await createSourceControlProvider(
            resolveSourceControlConfig({
                VITEHUB_GITHUB_APP_ID: "123456",
                VITEHUB_GITHUB_PRIVATE_KEY: pem,
                VITEHUB_GITHUB_INSTALLATION_ID: "987654",
                FORGES_GITHUB_READ_ONLY: "true",
            }),
            {
                fetchImpl: async (_input, init) => {
                    seenUserAgents.push(new Headers(init?.headers).get("user-agent") ?? "");
                    return new Response(
                        JSON.stringify({ token: "ghs_ro", expires_at: futureExpiry }),
                        { status: 201, headers: { "content-type": "application/json" } },
                    );
                },
            },
        );
        expect(seenUserAgents).toContain(SOURCE_CONTROL_USER_AGENT);
        await expect(
            provider.threads.create(
                { forge: "github", instance: "github.com", owner: "liria24", name: "voicett" },
                { kind: "issue", title: "Blocked", body: "read-only" },
            ),
        ).rejects.toThrow(/read-only/i);
    });

    test("keeps latest PR review per author (WB-M08), does not negative-cache rate-limited scanners (WB-M09), and uses short degraded TTL (WB-M14)", async () => {
        const pem = await generateTestRsaPkcs8Pem();
        const env: EnvRecord = {
            FORGES_GITHUB_APP_ID: "6361919",
            FORGES_GITHUB_PRIVATE_KEY: pem,
            FORGES_GITHUB_INSTALLATION_ID: "196536189",
            FORGES_GITHUB_REPOS: "liria24/voicett",
        };

        let codeScanCalls = 0;
        let graphqlCalls = 0;
        let canceledBodies = 0;
        const mockFetch = async (input: string | URL | Request): Promise<Response> => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url.includes("/access_tokens")) {
                return new Response(
                    JSON.stringify({ token: "ghs_tok", expires_at: "2026-12-23T14:00:00Z" }),
                    { status: 201 },
                );
            }
            if (url === "https://api.github.com/graphql") {
                graphqlCalls++;
                return new Response(
                    JSON.stringify({
                        data: {
                            r0: {
                                nameWithOwner: "liria24/voicett",
                                url: "https://github.com/liria24/voicett",
                                openIssues: { totalCount: 0 },
                                pullRequests: {
                                    nodes: [
                                        {
                                            number: 42,
                                            title: "Review order test",
                                            state: "OPEN",
                                            isDraft: false,
                                            url: "https://github.com/liria24/voicett/pull/42",
                                            author: { login: "dev" },
                                            labels: { nodes: [] },
                                            reviews: {
                                                nodes: [
                                                    {
                                                        state: "CHANGES_REQUESTED",
                                                        author: { login: "alice" },
                                                    },
                                                    {
                                                        state: "COMMENTED",
                                                        author: { login: "bob" },
                                                    },
                                                    {
                                                        state: "APPROVED",
                                                        author: { login: "alice" },
                                                    },
                                                ],
                                            },
                                            commits: { nodes: [] },
                                        },
                                    ],
                                },
                                issues: { nodes: [] },
                                vulnerabilityAlerts: null,
                            },
                        },
                        errors: [
                            {
                                type: "RATE_LIMITED",
                                path: ["r0", "vulnerabilityAlerts"],
                                message: "API rate limit exceeded",
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }
            if (url.includes("/actions/runs")) {
                return new Response(JSON.stringify({ workflow_runs: [] }), { status: 200 });
            }
            if (url.includes("/code-scanning/alerts")) {
                codeScanCalls++;
                const body = new ReadableStream<Uint8Array>({
                    start(controller) {
                        controller.enqueue(new TextEncoder().encode("rate limited"));
                    },
                    cancel() {
                        canceledBodies++;
                    },
                });
                return new Response(body, {
                    status: 403,
                    headers: { "x-ratelimit-remaining": "0" },
                });
            }
            if (url.includes("/secret-scanning/alerts")) {
                return new Response(JSON.stringify({ message: "not enabled" }), { status: 404 });
            }
            return new Response("{}", { status: 404 });
        };

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const snap1 = await fetchSourceControlSnapshot(env, {
            state: "open",
            nowMs,
            fetchImpl: mockFetch,
        });

        // WB-M08: alice's latest review is APPROVED (not stale CHANGES_REQUESTED).
        const aliceReview = snap1.pull_requests[0]?.reviewers.find((r) => r.login === "alice");
        expect(aliceReview?.state).toBe("approved");

        // WB-M09: GraphQL RATE_LIMITED and REST 403 x-ratelimit-remaining: 0 are "error", NOT "unavailable".
        const depSource = snap1.security_sources.find((s) => s.source === "github_dependabot");
        const codeSource = snap1.security_sources.find((s) => s.source === "github_code_scanning");
        const secretSource = snap1.security_sources.find(
            (s) => s.source === "github_secret_scanning",
        );
        expect(depSource?.status).toBe("error");
        expect(codeSource?.status).toBe("error");
        expect(secretSource?.status).toBe("unavailable");
        expect(canceledBodies).toBe(1);

        // WB-M14 + WB-M09: Degraded snapshot expires after short TTL (25s) and code_scanning is NOT 6h-cached!
        await fetchSourceControlSnapshot(env, {
            state: "open",
            nowMs: nowMs + SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS + 1_000,
            fetchImpl: mockFetch,
            refresh: true,
        });
        expect(graphqlCalls).toBe(2);
        expect(codeScanCalls).toBe(2);
    });

    test("aligns open_issues_count (WB-L11), recalculates filtered security_sources (WB-M15), and invalidates D1/Edge on createRepositoryIssue (WB-M10)", async () => {
        const pem = await generateTestRsaPkcs8Pem();
        const { db, rows } = createMockD1();
        const provider = fake({
            seed: {
                repos: [
                    { repo: "liria24/voicett", defaultBranch: "main" },
                    { repo: "liry24/voicevox-go", defaultBranch: "main" },
                ],
            },
        });

        const env = createTestEnv({
            FORGES_GITHUB_PRIVATE_KEY: pem,
            FORGES_GITHUB_REPOS: "liria24/voicett,liry24/voicevox-go",
            DB: db,
        });
        const nowMs = Date.parse("2026-12-23T12:00:00Z");

        const mockFetch = async (
            input: string | URL | Request,
            init?: RequestInit,
        ): Promise<Response> => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url.includes("/repos/liry24/voicevox-go/installation")) {
                return new Response(JSON.stringify({ id: 222222 }), { status: 200 });
            }
            if (url.includes("/app/installations/987654/access_tokens")) {
                return new Response(
                    JSON.stringify({ token: "ghs_liria24", expires_at: "2026-12-23T14:00:00Z" }),
                    { status: 201 },
                );
            }
            if (url.includes("/app/installations/222222/access_tokens")) {
                return new Response(
                    JSON.stringify({ token: "ghs_liry24", expires_at: "2026-12-23T14:00:00Z" }),
                    { status: 201 },
                );
            }
            if (url === "https://api.github.com/graphql") {
                const auth = new Headers(init?.headers).get("authorization");
                if (auth === "Bearer ghs_liria24") {
                    return new Response(
                        JSON.stringify({
                            data: {
                                r0: {
                                    nameWithOwner: "liria24/voicett",
                                    url: "https://github.com/liria24/voicett",
                                    defaultBranchRef: { name: "main" },
                                    openIssues: { totalCount: 1 },
                                    pullRequests: {
                                        nodes: [
                                            {
                                                number: 1,
                                                title: "PR 1",
                                                state: "OPEN",
                                                isDraft: false,
                                                url: "https://github.com/liria24/voicett/pull/1",
                                                labels: { nodes: [] },
                                                reviews: { nodes: [] },
                                                commits: { nodes: [] },
                                            },
                                        ],
                                    },
                                    issues: {
                                        nodes: [
                                            {
                                                number: 2,
                                                title: "Issue 1",
                                                state: "OPEN",
                                                url: "https://github.com/liria24/voicett/issues/2",
                                                labels: { nodes: [] },
                                            },
                                        ],
                                    },
                                    vulnerabilityAlerts: {
                                        nodes: [
                                            {
                                                id: "VA_A",
                                                number: 1,
                                                createdAt: "2026-12-23T11:00:00Z",
                                                securityVulnerability: {
                                                    severity: "HIGH",
                                                    package: { name: "pkg", ecosystem: "NPM" },
                                                    advisory: {
                                                        ghsaId: "GHSA-1111-2222-3333",
                                                        summary: "Vuln A",
                                                        identifiers: [
                                                            {
                                                                type: "GHSA",
                                                                value: "GHSA-1111-2222-3333",
                                                            },
                                                        ],
                                                    },
                                                },
                                            },
                                        ],
                                    },
                                },
                            },
                        }),
                        { status: 200 },
                    );
                }
                return new Response(
                    JSON.stringify({
                        data: {
                            r0: {
                                nameWithOwner: "liry24/voicevox-go",
                                url: "https://github.com/liry24/voicevox-go",
                                defaultBranchRef: { name: "main" },
                                openIssues: { totalCount: 0 },
                                pullRequests: { nodes: [] },
                                issues: { nodes: [] },
                                vulnerabilityAlerts: { nodes: [] },
                            },
                        },
                    }),
                    { status: 200 },
                );
            }
            if (url.includes("/repos/liry24/voicevox-go/code-scanning/alerts")) {
                return new Response(
                    JSON.stringify([
                        {
                            number: 2,
                            state: "open",
                            rule: {
                                security_severity_level: "critical",
                                description: "Code alert B",
                            },
                            html_url:
                                "https://github.com/liry24/voicevox-go/security/code-scanning/2",
                            created_at: "2026-12-23T11:30:00Z",
                        },
                    ]),
                    { status: 200 },
                );
            }
            if (url.includes("/actions/runs")) {
                return new Response(JSON.stringify({ workflow_runs: [] }), { status: 200 });
            }
            return new Response(JSON.stringify({ message: "not enabled" }), { status: 404 });
        };

        const snap = await fetchSourceControlSnapshot(env, {
            state: "open",
            nowMs,
            fetchImpl: mockFetch,
        });

        // WB-L11: open_issues_count excludes PRs (1 issue, not 2).
        const voicettRepo = snap.repos.find((r) => r.full_name === "liria24/voicett");
        expect(voicettRepo?.open_issues_count).toBe(1);

        // WB-M15: filterSourceControlSnapshot recalculates security_sources for the filtered repo.
        const filtered = filterSourceControlSnapshot(snap, "liria24/voicett");
        expect(filtered.repos.length).toBe(1);
        expect(filtered.security_alerts.length).toBe(1);
        expect(filtered.security_sources.find((s) => s.source === "github_dependabot")?.count).toBe(
            1,
        );
        expect(
            filtered.security_sources.find((s) => s.source === "github_code_scanning")?.count,
        ).toBe(0);

        // Confirm D1 cache row was populated, then verify createRepositoryIssue invalidates D1 + Edge + memory (WB-M10).
        expect(rows.size).toBeGreaterThan(0);
        const deletedEdgeUrls: string[] = [];
        const globalWithCaches = globalThis as unknown as { caches?: { default?: Cache } };
        const prevCaches = globalWithCaches.caches;
        globalWithCaches.caches = {
            default: {
                async match() {
                    return undefined;
                },
                async put() {},
                async delete(req: RequestInfo | URL) {
                    const url =
                        typeof req === "string" ? req : req instanceof URL ? req.href : req.url;
                    deletedEdgeUrls.push(url);
                    return true;
                },
            } as unknown as Cache,
        };
        try {
            await createRepositoryIssue(
                env,
                { title: "New issue invalidating cache", body: "body" },
                { provider },
            );
        } finally {
            if (prevCaches === undefined) {
                delete globalWithCaches.caches;
            } else {
                globalWithCaches.caches = prevCaches;
            }
        }
        expect(rows.size).toBe(0);
        expect(deletedEdgeUrls.some((u) => u.includes("/snapshot/"))).toBe(true);
    });

    test("avoids background revalidation on cache-only stale read (WP-H04), backfills Edge on D1 hit (WP-M07), and prevents SWR stampede (WP-H03)", async () => {
        const { db, rows } = createMockD1();
        const env = createTestEnv({ DB: db });
        const nowMs = Date.parse("2026-12-23T12:00:00Z");

        const edgeStore = new Map<string, Response>();
        let edgePuts = 0;
        const mockCache = {
            async match(req: RequestInfo | URL) {
                const url = typeof req === "string" ? req : req instanceof URL ? req.href : req.url;
                const hit = edgeStore.get(url);
                return hit ? hit.clone() : undefined;
            },
            async put(req: RequestInfo | URL, res: Response) {
                edgePuts++;
                const url = typeof req === "string" ? req : req instanceof URL ? req.href : req.url;
                edgeStore.set(url, res.clone());
            },
            async delete(req: RequestInfo | URL) {
                const url = typeof req === "string" ? req : req instanceof URL ? req.href : req.url;
                return edgeStore.delete(url);
            },
        } as unknown as Cache;

        const globalWithCaches = globalThis as unknown as { caches?: { default?: Cache } };
        const prevCaches = globalWithCaches.caches;
        globalWithCaches.caches = { default: mockCache };
        try {
            const sample = { ok: true, items: [1, 2, 3] };
            const waitPromises: Array<Promise<unknown>> = [];
            writeSwrCache({
                namespace: "test-swr",
                key: "k1",
                value: sample,
                nowMs,
                ttlMs: 60_000,
                staleGraceMs: 600_000,
                env,
                waitUntil: (p) => waitPromises.push(p),
            });
            await Promise.all(waitPromises);
            expect(edgePuts).toBe(1);
            expect(rows.has("test-swr:k1")).toBe(true);

            // Clear memory + Edge so read hits D1 and backfills Edge Cache (WP-M07).
            resetSourceControlCacheForTest();
            edgeStore.clear();
            waitPromises.length = 0;
            const d1Hit = await readSwrCache<typeof sample>({
                namespace: "test-swr",
                key: "k1",
                nowMs: nowMs + 10_000,
                staleGraceMs: 600_000,
                env,
                waitUntil: (p) => waitPromises.push(p),
            });
            await Promise.all(waitPromises);
            expect(d1Hit?.layer).toBe("d1");
            expect(d1Hit?.stale).toBe(false);
            expect(edgePuts).toBe(2); // Backfilled Edge Cache!
            expect(edgeStore.size).toBe(1);

            // WP-H03: scheduleSwrRevalidation suppresses duplicate stampede within cooldown lease.
            let revalidateRuns = 0;
            waitPromises.length = 0;
            const firstScheduled = scheduleSwrRevalidation({
                namespace: "test-swr",
                key: "k1",
                nowMs: nowMs + 120_000,
                env,
                waitUntil: (p) => waitPromises.push(p),
                task: async () => {
                    revalidateRuns++;
                },
            });
            const secondScheduled = scheduleSwrRevalidation({
                namespace: "test-swr",
                key: "k1",
                nowMs: nowMs + 121_000,
                env,
                waitUntil: (p) => waitPromises.push(p),
                task: async () => {
                    revalidateRuns++;
                },
            });
            await Promise.all(waitPromises);
            expect(firstScheduled).toBe(true);
            expect(secondScheduled).toBe(false);
            expect(revalidateRuns).toBe(1);

            // WP-H04: readCachedSourceControlSnapshot on stale hit does NOT trigger revalidation by default.
            writeSwrCache({
                namespace: "snapshot",
                key: "liria24/voicett:open:rw",
                value: {
                    configured: true,
                    available: true,
                    can_write: true,
                    fetched_at: new Date(nowMs).toISOString(),
                    cached: false,
                    state: "open",
                    repo: {
                        owner: "liria24",
                        name: "voicett",
                        full_name: "liria24/voicett",
                        url: "",
                    },
                    repos: [],
                    pull_requests: [],
                    issues: [],
                    dependency_prs: [],
                    ci_runs: [],
                    security_alerts: [],
                    security_sources: [],
                },
                nowMs,
                ttlMs: SOURCE_CONTROL_CACHE_TTL_MS,
                staleGraceMs: 86_400_000,
                env,
            });
            let bgRevalidationCalls = 0;
            const staleSnap = await readCachedSourceControlSnapshot(env, {
                state: "open",
                nowMs: nowMs + SOURCE_CONTROL_CACHE_TTL_MS + 60_000,
                waitUntil: () => {
                    bgRevalidationCalls++;
                },
            });
            expect(staleSnap?.stale).toBe(true);
            expect(bgRevalidationCalls).toBe(0);
        } finally {
            if (prevCaches === undefined) {
                delete globalWithCaches.caches;
            } else {
                globalWithCaches.caches = prevCaches;
            }
        }
    });
});
