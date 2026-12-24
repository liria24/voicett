import { beforeEach, describe, expect, test } from "bun:test";
import { fake } from "forges/fake";
import type { EnvRecord } from "../server/utils/env";
import {
    createGitHubUserAgentFetch,
    createRepositoryIssue,
    DEFAULT_SOURCE_CONTROL_REPOS,
    fetchSourceControlSnapshot,
    normalizePrivateKeyPem,
    readCachedSourceControlSnapshot,
    resetSourceControlCacheForTest,
    resolveSourceControlConfig,
    SOURCE_CONTROL_CACHE_TTL_MS,
    SOURCE_CONTROL_USER_AGENT,
    SourceControlError,
} from "../server/utils/source-control-client";
import type { D1DatabaseLike, D1PreparedStatementLike } from "../server/utils/uptime-monitor";

function createTestEnv(overrides?: EnvRecord): EnvRecord {
    return {
        FORGES_GITHUB_APP_ID: "123456",
        FORGES_GITHUB_PRIVATE_KEY:
            "-----BEGIN PRIVATE KEY-----\\nMIIBVQIBADANBgkqhkiG9w0BAQEFAASCAT8wggE7AgEAAkEA\\n-----END PRIVATE KEY-----",
        FORGES_GITHUB_INSTALLATION_ID: "987654",
        FORGES_GITHUB_REPOS: "liria24/voicett",
        ...overrides,
    };
}

function createMockD1(): { db: D1DatabaseLike; rows: Map<string, { payload_json: string; fetched_at: number; expires_at: number }> } {
    const rows = new Map<string, { payload_json: string; fetched_at: number; expires_at: number }>();

    const db: D1DatabaseLike = {
        prepare(query: string): D1PreparedStatementLike {
            let bound: unknown[] = [];
            const stmt: D1PreparedStatementLike = {
                bind(...values: unknown[]) {
                    bound = values;
                    return stmt;
                },
                async first<T = Record<string, unknown>>() {
                    if (query.includes("FROM source_control_cache")) {
                        const key = String(bound[0] ?? "");
                        const hit = rows.get(key);
                        return (hit ?? null) as T | null;
                    }
                    return null;
                },
                async all<T = Record<string, unknown>>() {
                    return { results: [] as T[] };
                },
                async run() {
                    if (query.includes("INSERT INTO source_control_cache")) {
                        const key = String(bound[0] ?? "");
                        rows.set(key, {
                            payload_json: String(bound[1] ?? ""),
                            fetched_at: Number(bound[2] ?? 0),
                            expires_at: Number(bound[3] ?? 0),
                        });
                    }
                    return { success: true };
                },
            };
            return stmt;
        },
    };
    return { db, rows };
}

async function generateTestRsaPkcs8Pem(): Promise<string> {
    const pair = await crypto.subtle.generateKey(
        {
            name: "RSASSA-PKCS1-v1_5",
            modulusLength: 1024,
            publicExponent: new Uint8Array([1, 0, 1]),
            hash: "SHA-256",
        },
        true,
        ["sign", "verify"],
    );
    const pkcs8 = await crypto.subtle.exportKey("pkcs8", pair.privateKey);
    const bytes = new Uint8Array(pkcs8);
    let bin = "";
    for (const b of bytes) {
        bin += String.fromCharCode(b);
    }
    return `-----BEGIN PRIVATE KEY-----\n${btoa(bin)}\n-----END PRIVATE KEY-----`;
}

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
        expect(cfg.privateKey?.includes("\\n")).toBe(false);
        expect(
            normalizePrivateKeyPem(
                '"-----BEGIN RSA PRIVATE KEY-----\\nabc\\n-----END RSA PRIVATE KEY-----"',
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

    test("fetches PRs, Issues, Dependency PRs, CI runs, and Security Alerts across multiple repos via forges/fake", async () => {
        const provider = fake({
            seed: {
                repos: [
                    { repo: "liria24/voicett", defaultBranch: "main" },
                    { repo: "liry24/voicevox-go", defaultBranch: "main" },
                ],
                threads: [
                    {
                        repo: "liria24/voicett",
                        kind: "pull_request",
                        number: 18,
                        title: "Bump drizzle-orm from 1.0.0-rc.5 to 1.0.0-rc.6",
                        author: "dependabot[bot]",
                        labels: ["dependencies"],
                        checks: [{ name: "web", state: "success" }],
                    },
                    {
                        repo: "liry24/voicevox-go",
                        kind: "pull_request",
                        number: 4,
                        title: "Optimize ONNX session reuse",
                        isDraft: true,
                        author: "liry24",
                        checks: [{ name: "go-test", state: "failure" }],
                    },
                    {
                        repo: "liria24/voicett",
                        kind: "issue",
                        number: 20,
                        title: "Voice glitch on reconnect",
                        labels: ["bug"],
                    },
                ],
                runs: [
                    {
                        repo: "liria24/voicett",
                        name: "CI",
                        branch: "main",
                        sha: "abcdef1234567890",
                        state: "success",
                    },
                ],
                securityAlerts: [
                    {
                        repo: "liria24/voicett",
                        kind: "dependency",
                        title: "GHSA-aaaa-bbbb-cccc Prototype pollution in foo",
                        severity: "high",
                        package: { ecosystem: "npm", name: "foo", fixedIn: "2.0.1" },
                    },
                    {
                        repo: "liry24/voicevox-go",
                        kind: "code_scanning",
                        title: "Potential unsafe pointer",
                        severity: "critical",
                    },
                ],
            },
        });

        const env = createTestEnv({
            FORGES_GITHUB_REPOS: "liria24/voicett,liry24/voicevox-go",
        });

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const snap = await fetchSourceControlSnapshot(env, {
            state: "open",
            nowMs,
            provider,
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
            provider,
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

        const mockFetch = async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
            const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;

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
                                rateLimit: { remaining: 4950, limit: 5000, resetAt: "2026-12-23T13:00:00Z" },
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
                            rateLimit: { remaining: 4940, limit: 5000, resetAt: "2026-12-23T13:00:00Z" },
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
                                            labels: { nodes: [{ name: "enhancement", color: "a2eeef" }] },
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
        let seenUserAgent: string | null = null;
        const wrapped = createGitHubUserAgentFetch(async (_input, init) => {
            seenUserAgent = new Headers(init?.headers).get("user-agent");
            return new Response("{}", { status: 200 });
        });
        await wrapped("https://api.github.com/repos/liria24/voicett", {
            headers: { Accept: "application/vnd.github+json" },
        });
        expect(seenUserAgent).toBe(SOURCE_CONTROL_USER_AGENT);
    });
});
