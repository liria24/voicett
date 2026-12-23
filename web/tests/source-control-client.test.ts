import { beforeEach, describe, expect, test } from "bun:test";
import { fake } from "forges/fake";
import type { EnvRecord } from "../server/utils/env";
import {
    createGitHubUserAgentFetch,
    createRepositoryIssue,
    fetchSourceControlSnapshot,
    normalizePrivateKeyPem,
    resetSourceControlCacheForTest,
    resolveSourceControlConfig,
    SOURCE_CONTROL_USER_AGENT,
    SourceControlError,
} from "../server/utils/source-control-client";

const SAMPLE_PEM = "-----BEGIN PRIVATE KEY-----\\nMIIBVQIBADANBgkqhkiG9w0BAQEFAASCAT8wggE7AgEAAkEA\\n-----END PRIVATE KEY-----";

function createTestEnv(overrides?: EnvRecord): EnvRecord {
    return {
        FORGES_GITHUB_APP_ID: "123456",
        FORGES_GITHUB_PRIVATE_KEY: SAMPLE_PEM,
        FORGES_GITHUB_INSTALLATION_ID: "987654",
        FORGES_GITHUB_REPO: "liria24/voicett",
        ...overrides,
    };
}

describe("Source Control config & forges client", () => {
    beforeEach(() => {
        resetSourceControlCacheForTest();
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
        expect(normalizePrivateKeyPem('"-----BEGIN RSA PRIVATE KEY-----\\nabc\\n-----END RSA PRIVATE KEY-----"')).toBe(
            "-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----",
        );
    });

    test("rejects non-integer IDs and invalid repo slugs cleanly", () => {
        const badId = resolveSourceControlConfig(createTestEnv({ FORGES_GITHUB_APP_ID: "abc" }));
        expect(badId.configured).toBe(false);

        const badRepo = resolveSourceControlConfig(createTestEnv({ FORGES_GITHUB_REPO: "not-a-slug" }));
        expect(badRepo.configured).toBe(false);
    });

    test("returns unconfigured snapshot cleanly without credentials", async () => {
        const snap = await fetchSourceControlSnapshot({});
        expect(snap.configured).toBe(false);
        expect(snap.available).toBe(false);
        expect(snap.can_write).toBe(false);
        expect(snap.missing_env).toContain("FORGES_GITHUB_APP_ID");
    });

    test("fetches PRs, Issues, Dependency PRs, CI runs, and Security Alerts via forges/fake", async () => {
        const provider = fake({
            seed: {
                repos: [{ repo: "liria24/voicett", defaultBranch: "main" }],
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
                        repo: "liria24/voicett",
                        kind: "pull_request",
                        number: 19,
                        title: "Add source control tab",
                        isDraft: true,
                        author: "yoshi",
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
                        repo: "liria24/voicett",
                        kind: "code_scanning",
                        title: "Potential SQL injection",
                        severity: "critical",
                    },
                ],
            },
        });

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const snap = await fetchSourceControlSnapshot(createTestEnv(), {
            state: "open",
            nowMs,
            provider,
        });

        expect(snap.configured).toBe(true);
        expect(snap.available).toBe(true);
        expect(snap.can_write).toBe(true);
        expect(snap.cached).toBe(false);
        expect(snap.repo.default_branch).toBe("main");
        expect(snap.pull_requests.length).toBe(2);
        expect(snap.issues.length).toBe(1);
        expect(snap.dependency_prs.length).toBe(1);
        expect(snap.dependency_prs[0]?.number).toBe(18);
        expect(snap.ci_runs.length).toBe(1);
        expect(snap.ci_runs[0]?.name).toBe("CI");

        // Sorted by severity: critical before high
        expect(snap.security_alerts.length).toBe(2);
        expect(snap.security_alerts[0]?.severity).toBe("critical");
        expect(snap.security_alerts[1]?.severity).toBe("high");
        expect(snap.security_alerts[1]?.advisory_ids).toContain("GHSA-AAAA-BBBB-CCCC");
        expect(snap.security_alerts[1]?.fixed_version).toBe("2.0.1");

        // Second call within 2 minutes hits isolate cache
        const cached = await fetchSourceControlSnapshot(createTestEnv(), {
            state: "open",
            nowMs: nowMs + 30_000,
            provider,
        });
        expect(cached.cached).toBe(true);
    });

    test("degrades gracefully when one security alert scanner returns ForbiddenError", async () => {
        const provider = fake({
            seed: {
                repos: [{ repo: "liria24/voicett" }],
                securityAlerts: [
                    {
                        repo: "liria24/voicett",
                        kind: "dependency",
                        title: "Dependabot alert",
                        severity: "medium",
                    },
                ],
            },
        });
        const forbidden = new Error("Resource not accessible by integration");
        forbidden.name = "ForbiddenError";
        // First securityAlerts.list call (dependency) fails; remaining kinds still succeed cleanly.
        provider.failNext("securityAlerts.list", forbidden);

        const snap = await fetchSourceControlSnapshot(createTestEnv(), { provider });
        expect(snap.available).toBe(true);
        const depSource = snap.security_sources.find((s) => s.source === "github_dependabot");
        expect(depSource?.status).toBe("unavailable");
        const codeSource = snap.security_sources.find((s) => s.source === "github_code_scanning");
        expect(codeSource?.status).toBe("ok");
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

    test("reuses cached state-independent common slice (repo, CI, security) when switching open to closed", async () => {
        const provider = fake({
            seed: {
                repos: [{ repo: "liria24/voicett", defaultBranch: "main" }],
                threads: [
                    {
                        repo: "liria24/voicett",
                        kind: "pull_request",
                        number: 1,
                        title: "Open PR",
                    },
                ],
                runs: [
                    {
                        repo: "liria24/voicett",
                        name: "CI",
                        branch: "main",
                        sha: "1111111",
                        state: "success",
                    },
                ],
                securityAlerts: [
                    {
                        repo: "liria24/voicett",
                        kind: "dependency",
                        title: "Alert 1",
                        severity: "high",
                    },
                ],
            },
        });

        let repoGets = 0;
        let ciLists = 0;
        let alertLists = 0;
        const origRepoGet = provider.repos.get.bind(provider.repos);
        provider.repos.get = async (...args) => {
            repoGets++;
            return origRepoGet(...args);
        };
        const origCiList = provider.ci.runs.bind(provider.ci);
        provider.ci.runs = (...args) => {
            ciLists++;
            return origCiList(...args);
        };
        const origAlertList = provider.securityAlerts.list.bind(provider.securityAlerts);
        provider.securityAlerts.list = (...args) => {
            alertLists++;
            return origAlertList(...args);
        };

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const openSnap = await fetchSourceControlSnapshot(createTestEnv(), {
            state: "open",
            nowMs,
            provider,
        });
        expect(openSnap.available).toBe(true);
        expect(repoGets).toBe(1);
        expect(ciLists).toBe(1);
        expect(alertLists).toBeGreaterThan(0);
        const initialAlertLists = alertLists;

        // Switching to closed within TTL reuses repo/CI/security slice without refetching them.
        const closedSnap = await fetchSourceControlSnapshot(createTestEnv(), {
            state: "closed",
            nowMs: nowMs + 10_000,
            provider,
        });
        expect(closedSnap.available).toBe(true);
        expect(closedSnap.ci_runs.length).toBe(1);
        expect(closedSnap.security_alerts.length).toBe(1);
        expect(repoGets).toBe(1);
        expect(ciLists).toBe(1);
        expect(alertLists).toBe(initialAlertLists);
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
