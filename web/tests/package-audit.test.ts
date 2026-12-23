import { beforeEach, describe, expect, test } from "bun:test";
import { fake } from "forges/fake";
import type { EnvRecord } from "../server/utils/env";
import {
    classifyPackageUpdate,
    escapeGoModulePath,
    fetchSourceControlPackagesSnapshot,
    parseGoMod,
    parsePackageJson,
    resetPackageAuditCacheForTest,
} from "../server/utils/package-audit";
import type { FetchLike } from "../server/utils/voicett-client";
import type { SourceControlSecurityAlert } from "../shared/types/source-control";
import { mergeAndDeduplicateSecurityAlerts } from "../shared/utils/security-alerts";

const SAMPLE_GO_MOD = `module github.com/liria24/voicett

go 1.27.5

require (
	github.com/disgoorg/disgo v0.21.1-0.20261222031225-0b150d98e480
	github.com/gorilla/websocket v1.5.3
	golang.org/x/sync v0.25.0
)

require (
	golang.org/x/crypto v0.62.0 // indirect
)
`;

const SAMPLE_ROOT_PKG = JSON.stringify({
    name: "voicett",
    devDependencies: {
        railway: "^3.26.0",
    },
});

const SAMPLE_WEB_PKG = JSON.stringify({
    name: "voicett-web",
    dependencies: {
        nuxt: "5.0.0-alpha.0",
        zod: "^4.6.6",
    },
    devDependencies: {
        "@types/bun": "latest",
        wrangler: "^4",
    },
});

const TEST_ENV: EnvRecord = {
    FORGES_GITHUB_APP_ID: "123456",
    FORGES_GITHUB_PRIVATE_KEY:
        "-----BEGIN PRIVATE KEY-----\nMIIBVQIBADANBgkqhkiG9w0BAQEFAASCAT8wggE7AgEAAkEA\n-----END PRIVATE KEY-----",
    FORGES_GITHUB_INSTALLATION_ID: "987654",
    FORGES_GITHUB_REPO: "liria24/voicett",
};

describe("Package audit & OSV.dev scanner", () => {
    beforeEach(() => {
        resetPackageAuditCacheForTest();
    });

    test("parses go.mod direct and indirect dependencies", () => {
        const deps = parseGoMod(SAMPLE_GO_MOD);
        expect(deps.length).toBe(4);
        const direct = deps.filter((d) => d.section === "direct");
        const indirect = deps.filter((d) => d.section === "indirect");
        expect(direct.map((d) => d.name)).toEqual([
            "github.com/disgoorg/disgo",
            "github.com/gorilla/websocket",
            "golang.org/x/sync",
        ]);
        expect(indirect.map((d) => d.name)).toEqual(["golang.org/x/crypto"]);
    });

    test("parses package.json dependencies and handles concrete vs non-concrete specs", () => {
        const deps = parsePackageJson(SAMPLE_WEB_PKG, "web/package.json");
        const byName = new Map(deps.map((d) => [d.name, d]));
        expect(byName.get("nuxt")?.currentVersion).toBe("5.0.0-alpha.0");
        expect(byName.get("zod")?.currentVersion).toBe("4.6.6");
        expect(byName.get("@types/bun")?.currentVersion).toBeNull();
        expect(byName.get("wrangler")?.currentVersion).toBeNull();
    });

    test("escapes uppercase letters in Go module paths per proxy protocol", () => {
        expect(escapeGoModulePath("github.com/Azure/go-autorest")).toBe(
            "github.com/!azure/go-autorest",
        );
    });

    test("classifies major, minor, patch, prerelease, and major-only ranges accurately", () => {
        expect(classifyPackageUpdate("^1.5.3", "1.5.3", "2.0.0")).toBe("major");
        expect(classifyPackageUpdate("^1.5.3", "1.5.3", "1.6.0")).toBe("minor");
        expect(classifyPackageUpdate("^1.5.3", "1.5.3", "1.5.4")).toBe("patch");
        expect(classifyPackageUpdate("^1.5.3", "1.5.3", "1.5.3")).toBe("up_to_date");
        // Intentional alpha/rc/pseudo-version ahead of stable latest is NOT flagged outdated
        expect(classifyPackageUpdate("5.0.0-alpha.0", "5.0.0-alpha.0", "4.3.0")).toBe("prerelease");
        expect(
            classifyPackageUpdate(
                "v0.21.1-0.20261222031225-0b150d98e480",
                "v0.21.1-0.20261222031225-0b150d98e480",
                "v0.20.0",
            ),
        ).toBe("prerelease");
        // Major-only spec "^4"
        expect(classifyPackageUpdate("^4", null, "4.177.0")).toBe("up_to_date");
        expect(classifyPackageUpdate("^4", null, "5.0.0")).toBe("major");
    });

    test("deduplicates overlapping GitHub Dependabot and OSV.dev alerts by advisory ID", () => {
        const ghAlerts: SourceControlSecurityAlert[] = [
            {
                id: "github_dependabot:1",
                advisory_ids: ["GHSA-1111-2222-3333", "CVE-2026-1000"],
                source: "github_dependabot",
                kind: "dependency",
                severity: "high",
                state: "open",
                title: "Vulnerability in websocket",
                package_name: "github.com/gorilla/websocket",
                ecosystem: "go",
            },
        ];
        const osvAlerts: SourceControlSecurityAlert[] = [
            {
                id: "osv:GO-2026-9999:github.com/gorilla/websocket",
                advisory_ids: ["GO-2026-9999", "CVE-2026-1000"],
                source: "osv",
                kind: "dependency",
                severity: "high",
                state: "open",
                title: "Duplicate CVE via OSV",
                package_name: "github.com/gorilla/websocket",
                ecosystem: "go",
            },
            {
                id: "osv:GO-2026-8888:golang.org/x/crypto",
                advisory_ids: ["GO-2026-8888"],
                source: "osv",
                kind: "dependency",
                severity: "critical",
                state: "open",
                title: "Crypto advisory",
                package_name: "golang.org/x/crypto",
                ecosystem: "go",
            },
        ];

        const merged = mergeAndDeduplicateSecurityAlerts(ghAlerts, osvAlerts);
        expect(merged.length).toBe(2);
        expect(merged[0]?.id).toBe("osv:GO-2026-8888:golang.org/x/crypto");
        expect(merged[1]?.id).toBe("github_dependabot:1");
    });

    test("audits manifests via forges/fake, registries, and OSV.dev batch API with caching", async () => {
        const provider = fake({
            seed: {
                repos: [{ repo: "liria24/voicett" }],
                files: [
                    { repo: "liria24/voicett", path: "go.mod", content: SAMPLE_GO_MOD },
                    { repo: "liria24/voicett", path: "package.json", content: SAMPLE_ROOT_PKG },
                    { repo: "liria24/voicett", path: "web/package.json", content: SAMPLE_WEB_PKG },
                ],
            },
        });

        let osvQueriesSeen = 0;
        let fetchCalls = 0;
        const mockFetch: FetchLike = async (input, init) => {
            fetchCalls++;
            const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;

            if (url === "https://api.osv.dev/v1/querybatch") {
                const payload = JSON.parse(String(init?.body)) as {
                    queries: Array<{ package: { name: string; ecosystem: string }; version: string }>;
                };
                osvQueriesSeen = payload.queries.length;
                // Indirect Go dep golang.org/x/crypto MUST be included in OSV batch!
                const results = payload.queries.map((q) =>
                    q.package.name === "golang.org/x/crypto"
                        ? { vulns: [{ id: "GO-2026-0001", modified: "2026-12-20T00:00:00Z" }] }
                        : {},
                );
                return new Response(JSON.stringify({ results }), { status: 200 });
            }

            if (url === "https://api.osv.dev/v1/vulns/GO-2026-0001") {
                return new Response(
                    JSON.stringify({
                        id: "GO-2026-0001",
                        summary: "SSH handshake flaw in golang.org/x/crypto",
                        aliases: ["CVE-2026-5555", "GHSA-xxxx-yyyy-zzzz"],
                        published: "2026-12-19T00:00:00Z",
                        database_specific: { severity: "HIGH" },
                        affected: [
                            {
                                package: { name: "golang.org/x/crypto", ecosystem: "Go" },
                                ranges: [{ events: [{ introduced: "0" }, { fixed: "0.63.0" }] }],
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }

            if (url.includes("proxy.golang.org/github.com/gorilla/websocket/@latest")) {
                return new Response(JSON.stringify({ Version: "v1.6.0" }), { status: 200 });
            }
            if (url.includes("proxy.golang.org/golang.org/x/sync/@latest")) {
                return new Response(JSON.stringify({ Version: "v0.25.0" }), { status: 200 });
            }
            if (url.includes("proxy.golang.org/github.com/disgoorg/disgo/@latest")) {
                return new Response(JSON.stringify({ Version: "v0.20.0" }), { status: 200 });
            }
            if (url.includes("registry.npmjs.org/zod/latest")) {
                return new Response(JSON.stringify({ version: "4.6.8" }), { status: 200 });
            }
            if (url.includes("registry.npmjs.org/railway/latest")) {
                return new Response(JSON.stringify({ version: "4.0.0" }), { status: 200 });
            }
            if (url.includes("registry.npmjs.org/nuxt/latest")) {
                return new Response(JSON.stringify({ version: "4.2.0" }), { status: 200 });
            }
            if (url.includes("registry.npmjs.org/wrangler/latest")) {
                return new Response(JSON.stringify({ version: "4.177.0" }), { status: 200 });
            }
            if (url.includes("registry.npmjs.org/%40types/bun/latest")) {
                return new Response(JSON.stringify({ version: "1.5.0" }), { status: 200 });
            }
            return new Response(JSON.stringify({}), { status: 404 });
        };

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const snap = await fetchSourceControlPackagesSnapshot(TEST_ENV, {
            nowMs,
            provider,
            fetchImpl: mockFetch,
        });

        expect(snap.available).toBe(true);
        expect(snap.cached).toBe(false);
        expect(snap.manifests_read).toEqual(["go.mod", "package.json", "web/package.json"]);
        // 4 Go (incl. indirect) + 3 concrete npm (railway, nuxt, zod) = 7 OSV queries
        expect(osvQueriesSeen).toBe(7);
        expect(snap.osv_alerts.length).toBe(1);
        expect(snap.osv_alerts[0]?.severity).toBe("high");
        expect(snap.osv_alerts[0]?.fixed_version).toBe("0.63.0");
        expect(snap.osv_alerts[0]?.advisory_ids).toContain("CVE-2026-5555");

        expect(snap.summary.major).toBe(1); // railway 3.26.0 -> 4.0.0
        expect(snap.summary.minor).toBe(1); // websocket 1.5.3 -> 1.6.0
        expect(snap.summary.patch).toBe(1); // zod 4.6.6 -> 4.6.8
        expect(snap.summary.outdated).toBe(3);
        expect(snap.summary.prerelease).toBe(2); // nuxt alpha & disgo pseudo-version

        const callsAfterFirst = fetchCalls;
        const cached = await fetchSourceControlPackagesSnapshot(TEST_ENV, {
            nowMs: nowMs + 60_000,
            provider,
            fetchImpl: mockFetch,
        });
        expect(cached.cached).toBe(true);
        expect(fetchCalls).toBe(callsAfterFirst);
    });
});
