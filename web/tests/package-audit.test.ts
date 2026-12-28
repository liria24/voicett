import { beforeEach, describe, expect, test } from "vitest";

import type { EnvRecord } from "../server/utils/env";
import type { FetchLike } from "../server/utils/http-client";
import {
    MAX_REGISTRY_MEMORY_ENTRIES,
    REGISTRY_NEGATIVE_CACHE_TTL_MS,
    SubrequestBudget,
    classifyPackageUpdate,
    computeCvssBaseScore,
    cratesIndexPath,
    escapeGoModulePath,
    fetchSourceControlPackagesSnapshot,
    filterPackageUpdatesSnapshot,
    getPackageAuditMemoryCacheSizesForTest,
    mapOsvSeverity,
    parseCargoToml,
    parseCratesIndexLatest,
    parseGoMod,
    parsePackageJson,
    queryOsvVulnerabilities,
    readCachedSourceControlPackagesSnapshot,
    resetPackageAuditCacheForTest,
} from "../server/utils/package-audit";
import { resetSourceControlCacheForTest } from "../server/utils/source-control-client";
import type { SourceControlSecurityAlert } from "../shared/types/source-control";
import {
    mergeAndDeduplicateSecurityAlerts,
    sortSecurityAlertsBySeverity,
} from "../shared/utils/security-alerts";
import { getTestRsaPkcs8Pem } from "./helpers/test-crypto";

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

const SAMPLE_CARGO_TOML = `[workspace]
members = ["crates/*"]

[workspace.dependencies]
anyhow = "1.0.99" # inline comment
async_zip = "=0.0.16"
divan = { version = "4.2.1", package = "codspeed-divan-compat" }
enum-map = "3.0.0-beta.2"
ort = { git = "https://github.com/pykeio/ort.git", rev = "abc" }
local_util = { path = "crates/local_util" }

[workspace.dependencies.open_jtalk]
git = "https://github.com/VOICEVOX/open_jtalk-rs.git"
rev = "7c87b42"

[dev-dependencies.serde_json]
version = "1.0.140"
`;

async function createTestEnv(overrides?: EnvRecord): Promise<EnvRecord> {
    return {
        FORGES_GITHUB_APP_ID: "123456",
        FORGES_GITHUB_PRIVATE_KEY: await getTestRsaPkcs8Pem(),
        FORGES_GITHUB_INSTALLATION_ID: "987654",
        FORGES_GITHUB_REPOS: "liria24/voicett,liry24/voicevox_core",
        ...overrides,
    };
}

interface RepoManifestFiles {
    goMod?: string;
    rootPkg?: string;
    webPkg?: string;
    cargoToml?: string;
}

function createManifestFetchStub(
    filesByRepo: Record<string, RepoManifestFiles>,
    delegate: FetchLike,
    options?: { onGraphql?: () => void },
): FetchLike {
    return async (input, init) => {
        const url =
            typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (url.includes("/access_tokens")) {
            const futureExpiry = new Date(Date.now() + 50 * 60 * 1000).toISOString();
            return new Response(
                JSON.stringify({ token: "ghs_test_manifest", expires_at: futureExpiry }),
                { status: 201 },
            );
        }
        if (url.endsWith("/installation")) {
            return new Response(JSON.stringify({ id: 777777 }), { status: 200 });
        }
        if (url === "https://api.github.com/graphql") {
            options?.onGraphql?.();
            const body = JSON.parse(String(init?.body ?? "{}")) as { query?: string };
            const query = body.query ?? "";
            const data: Record<string, Record<string, { text: string } | null>> = {};
            const repoRe = /r(\d+):\s*repository\(owner:\s*"([^"]+)",\s*name:\s*"([^"]+)"\)/g;
            for (const match of query.matchAll(repoRe)) {
                const alias = `r${match[1]}`;
                const fullName = `${match[2]}/${match[3]}`;
                const files = filesByRepo[fullName];
                if (!files) {
                    continue;
                }
                data[alias] = {
                    goMod: files.goMod !== undefined ? { text: files.goMod } : null,
                    rootPkg: files.rootPkg !== undefined ? { text: files.rootPkg } : null,
                    webPkg: files.webPkg !== undefined ? { text: files.webPkg } : null,
                    cargoToml: files.cargoToml !== undefined ? { text: files.cargoToml } : null,
                };
            }
            return new Response(JSON.stringify({ data }), { status: 200 });
        }
        return delegate(input, init);
    };
}

describe("Package audit & OSV.dev scanner (Go, npm, Cargo)", () => {
    beforeEach(() => {
        resetPackageAuditCacheForTest();
        resetSourceControlCacheForTest();
    });

    test("parses go.mod direct and indirect dependencies", () => {
        const deps = parseGoMod(SAMPLE_GO_MOD, "liria24/voicett");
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
        const deps = parsePackageJson(SAMPLE_WEB_PKG, "web/package.json", "liria24/voicett");
        const byName = new Map(deps.map((d) => [d.name, d]));
        expect(byName.get("nuxt")?.currentVersion).toBe("5.0.0-alpha.0");
        expect(byName.get("zod")?.currentVersion).toBe("4.6.6");
        expect(byName.get("@types/bun")?.currentVersion).toBeNull();
        expect(byName.get("wrangler")?.currentVersion).toBeNull();
    });

    test("parses Cargo.toml workspace dependencies, crate renames, sub-tables, and skips git/path deps", () => {
        const deps = parseCargoToml(SAMPLE_CARGO_TOML, "Cargo.toml", "liry24/voicevox_core");
        const byName = new Map(deps.map((d) => [d.name, d]));
        expect(byName.get("anyhow")?.currentVersion).toBe("1.0.99");
        expect(byName.get("async_zip")?.currentVersion).toBe("0.0.16");
        // Renamed package uses actual crates.io name
        expect(byName.get("codspeed-divan-compat")?.currentVersion).toBe("4.2.1");
        expect(byName.has("divan")).toBe(false);
        expect(byName.get("enum-map")?.currentVersion).toBe("3.0.0-beta.2");
        expect(byName.get("serde_json")?.section).toBe("dev");
        // Git and local path dependencies are excluded
        expect(byName.has("ort")).toBe(false);
        expect(byName.has("local_util")).toBe(false);
        expect(byName.has("open_jtalk")).toBe(false);
    });

    test("computes crates.io sparse index paths and skips yanked versions", () => {
        expect(cratesIndexPath("a")).toBe("1/a");
        expect(cratesIndexPath("io")).toBe("2/io");
        expect(cratesIndexPath("syn")).toBe("3/s/syn");
        expect(cratesIndexPath("Anyhow")).toBe("an/yh/anyhow");

        const ndjson = [
            JSON.stringify({ name: "anyhow", vers: "1.0.99", yanked: false }),
            JSON.stringify({ name: "anyhow", vers: "1.0.100", yanked: false }),
            JSON.stringify({ name: "anyhow", vers: "1.0.101", yanked: true }),
            JSON.stringify({ name: "anyhow", vers: "2.0.0-alpha.1", yanked: false }),
        ].join("\n");
        expect(parseCratesIndexLatest(ndjson)).toBe("1.0.100");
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
        expect(classifyPackageUpdate("5.0.0-alpha.0", "5.0.0-alpha.0", "4.3.0")).toBe("prerelease");
        expect(classifyPackageUpdate("^4", null, "4.177.0")).toBe("up_to_date");
        expect(classifyPackageUpdate("^4", null, "5.0.0")).toBe("major");
    });

    test("deduplicates overlapping alerts per repository while preserving cross-repo alerts", () => {
        const ghAlerts: SourceControlSecurityAlert[] = [
            {
                repo: "liria24/voicett",
                id: "liria24/voicett:github_dependabot:1",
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
                repo: "liria24/voicett",
                id: "liria24/voicett:osv:GO-2026-9999:github.com/gorilla/websocket",
                advisory_ids: ["GO-2026-9999", "CVE-2026-1000"],
                source: "osv",
                kind: "dependency",
                severity: "high",
                state: "open",
                title: "Duplicate CVE in same repo",
                package_name: "github.com/gorilla/websocket",
                ecosystem: "go",
            },
            {
                repo: "liry24/voicevox-go",
                id: "liry24/voicevox-go:osv:GO-2026-9999:github.com/gorilla/websocket",
                advisory_ids: ["GO-2026-9999", "CVE-2026-1000"],
                source: "osv",
                kind: "dependency",
                severity: "high",
                state: "open",
                title: "Same CVE in another repo must be preserved",
                package_name: "github.com/gorilla/websocket",
                ecosystem: "go",
            },
        ];

        const merged = mergeAndDeduplicateSecurityAlerts(ghAlerts, osvAlerts);
        expect(merged.length).toBe(2);
        expect(merged.some((a) => a.repo === "liria24/voicett")).toBe(true);
        expect(merged.some((a) => a.repo === "liry24/voicevox-go")).toBe(true);
    });

    test("audits Go, npm, and Cargo manifests across repos via registries and OSV.dev with caching", async () => {
        const testEnv = await createTestEnv();

        let osvEcosystems: string[] = [];
        let fetchCalls = 0;
        const registryFetch: FetchLike = async (input, init) => {
            fetchCalls++;
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;

            if (url === "https://api.osv.dev/v1/querybatch") {
                const payload = JSON.parse(String(init?.body)) as {
                    queries: Array<{
                        package: { name: string; ecosystem: string };
                        version: string;
                    }>;
                };
                osvEcosystems = Array.from(
                    new Set(payload.queries.map((q) => q.package.ecosystem)),
                );
                const results = payload.queries.map((q) =>
                    q.package.name === "anyhow"
                        ? { vulns: [{ id: "RUSTSEC-2026-0001", modified: "2026-12-20T00:00:00Z" }] }
                        : {},
                );
                return new Response(JSON.stringify({ results }), { status: 200 });
            }

            if (url === "https://api.osv.dev/v1/vulns/RUSTSEC-2026-0001") {
                return new Response(
                    JSON.stringify({
                        id: "RUSTSEC-2026-0001",
                        summary: "Sample Rust advisory",
                        aliases: ["CVE-2026-7777"],
                        published: "2026-12-19T00:00:00Z",
                        database_specific: { severity: "HIGH" },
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
            if (url.includes("index.crates.io/an/yh/anyhow")) {
                return new Response(
                    JSON.stringify({ name: "anyhow", vers: "1.0.100", yanked: false }),
                    {
                        status: 200,
                    },
                );
            }
            if (url.includes("index.crates.io/as/yn/async_zip")) {
                return new Response(
                    JSON.stringify({ name: "async_zip", vers: "0.0.17", yanked: false }),
                    {
                        status: 200,
                    },
                );
            }
            if (url.includes("index.crates.io/co/ds/codspeed-divan-compat")) {
                return new Response(
                    JSON.stringify({ name: "codspeed-divan-compat", vers: "4.2.1", yanked: false }),
                    { status: 200 },
                );
            }
            if (url.includes("index.crates.io/en/um/enum-map")) {
                return new Response(
                    JSON.stringify({ name: "enum-map", vers: "2.7.3", yanked: false }),
                    { status: 200 },
                );
            }
            if (url.includes("index.crates.io/se/rd/serde_json")) {
                return new Response(
                    JSON.stringify({ name: "serde_json", vers: "1.0.143", yanked: false }),
                    { status: 200 },
                );
            }
            return new Response(JSON.stringify({}), { status: 404 });
        };

        const mockFetch = createManifestFetchStub(
            {
                "liria24/voicett": {
                    goMod: SAMPLE_GO_MOD,
                    rootPkg: SAMPLE_ROOT_PKG,
                    webPkg: SAMPLE_WEB_PKG,
                },
                "liry24/voicevox_core": {
                    cargoToml: SAMPLE_CARGO_TOML,
                },
            },
            registryFetch,
        );

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const snap = await fetchSourceControlPackagesSnapshot(testEnv, {
            nowMs,
            fetchImpl: mockFetch,
        });

        expect(snap.available).toBe(true);
        expect(snap.repos).toEqual(["liria24/voicett", "liry24/voicevox_core"]);
        expect(osvEcosystems.sort()).toEqual(["Go", "crates.io", "npm"]);
        expect(snap.osv_alerts.length).toBe(1);
        expect(snap.osv_alerts[0]?.repo).toBe("liry24/voicevox_core");
        expect(snap.osv_alerts[0]?.ecosystem).toBe("cargo");

        const anyhow = snap.dependencies.find((d) => d.name === "anyhow");
        expect(anyhow?.repo).toBe("liry24/voicevox_core");
        expect(anyhow?.ecosystem).toBe("cargo");
        expect(anyhow?.update_kind).toBe("patch");

        const callsAfterFirst = fetchCalls;
        const cached = await fetchSourceControlPackagesSnapshot(testEnv, {
            nowMs: nowMs + 60_000,
            fetchImpl: mockFetch,
        });
        expect(cached.cached).toBe(true);
        expect(fetchCalls).toBe(callsAfterFirst);
    });

    test("evaluates CVSS v3.1, v3.0, v4.0, and numeric scores accurately in mapOsvSeverity (WB-H07)", () => {
        // Official CVSS v3.1 test vectors across Critical, High, Medium, Low, None.
        expect(computeCvssBaseScore("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H")).toBe(9.8);
        expect(computeCvssBaseScore("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H")).toBe(10.0);
        expect(computeCvssBaseScore("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:N/A:N")).toBe(7.5);
        expect(computeCvssBaseScore("CVSS:3.1/AV:N/AC:L/PR:N/UI:R/S:C/C:L/I:L/A:N")).toBe(6.1);
        expect(computeCvssBaseScore("CVSS:3.1/AV:L/AC:H/PR:H/UI:R/S:U/C:L/I:N/A:N")).toBe(1.8);
        expect(computeCvssBaseScore("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:N")).toBe(0);
        // CVSS v3.0 vector
        expect(computeCvssBaseScore("CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H")).toBe(9.8);
        // Plain numeric score
        expect(computeCvssBaseScore("8.8")).toBe(8.8);

        // mapOsvSeverity classifies CVSS v3.1 vectors accurately without database_specific.
        expect(
            mapOsvSeverity({
                severity: [
                    { type: "CVSS_V3", score: "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H" },
                ],
            }),
        ).toBe("critical");
        expect(
            mapOsvSeverity({
                severity: [
                    { type: "CVSS_V3", score: "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:N/A:N" },
                ],
            }),
        ).toBe("high");
        expect(
            mapOsvSeverity({
                severity: [
                    { type: "CVSS_V3", score: "CVSS:3.1/AV:N/AC:L/PR:N/UI:R/S:C/C:L/I:L/A:N" },
                ],
            }),
        ).toBe("medium");
        expect(
            mapOsvSeverity({
                severity: [
                    { type: "CVSS_V3", score: "CVSS:3.1/AV:L/AC:H/PR:H/UI:R/S:U/C:L/I:N/A:N" },
                ],
            }),
        ).toBe("low");
        // CVSS v4.0 critical/high/low classification
        expect(
            mapOsvSeverity({
                severity: [
                    {
                        type: "CVSS_V4",
                        score: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H",
                    },
                ],
            }),
        ).toBe("critical");
        expect(
            mapOsvSeverity({
                severity: [
                    {
                        type: "CVSS_V4",
                        score: "CVSS:4.0/AV:L/AC:H/AT:P/PR:H/UI:A/VC:L/VI:N/VA:N/SC:N/SI:N/SA:N",
                    },
                ],
            }),
        ).toBe("low");
        // database_specific.severity takes precedence when valid.
        expect(
            mapOsvSeverity({
                database_specific: { severity: "HIGH" },
                severity: [
                    { type: "CVSS_V3", score: "CVSS:3.1/AV:L/AC:H/PR:H/UI:R/S:U/C:L/I:N/A:N" },
                ],
            }),
        ).toBe("high");
    });

    test("parses Cargo.toml hyphenated keys, quoted tables, target deps, and ignores string-embedded tokens (WB-M13)", () => {
        const toml = `
[package.metadata.dependencies]
ignored_meta = "9.9.9"

[dependencies]
# Hyphenated keys & string values containing "path =" or "}" must not false-match.
my-crate = { version = "1.2.3", foo-version = "9.9.9", my-path = "not-a-path", features = ["path = foo", "a}b"] }
multiline-crate = {
    version = "0.8.1",
    features = ["brace}inside{string"]
}
git-dep = { version = "1.0.0", git = "https://example.com/repo.git" }
path-dep = { version = "1.0.0", path = "../local" }

[dependencies."quoted-crate"]
version = "2.4.0"

[workspace.dependencies.'single-quoted']
version = "3.1.0"

[target.'cfg(unix)'.dependencies]
libc = "0.2.170"

[target.'cfg(unix)'.dependencies.tokio]
version = "1.42.0"

[target.'cfg(windows)'.dev-dependencies."win-test"]
version = "0.5.0"
`;
        const deps = parseCargoToml(toml, "Cargo.toml", "liry24/voicevox_core");
        const byName = new Map(deps.map((d) => [d.name, d]));

        expect(byName.has("ignored_meta")).toBe(false);
        expect(byName.get("my-crate")?.currentVersion).toBe("1.2.3");
        expect(byName.get("multiline-crate")?.currentVersion).toBe("0.8.1");
        expect(byName.has("git-dep")).toBe(false);
        expect(byName.has("path-dep")).toBe(false);
        expect(byName.get("quoted-crate")?.currentVersion).toBe("2.4.0");
        expect(byName.get("single-quoted")?.currentVersion).toBe("3.1.0");
        expect(byName.get("libc")?.currentVersion).toBe("0.2.170");
        expect(byName.get("tokio")?.currentVersion).toBe("1.42.0");
        expect(byName.get("win-test")?.section).toBe("dev");
        expect(byName.get("win-test")?.currentVersion).toBe("0.5.0");
    });

    test("parses go.mod inline comments on require blocks and applies replace directives (WB-L09)", () => {
        const goMod = `module example.com/app

go 1.27.0

require ( // direct dependencies
	github.com/orig/mod v1.0.0
	github.com/local/mod v0.1.0
	github.com/kept/mod v2.3.4 // comment
) // end require

replace ( // replacements
	github.com/orig/mod v1.0.0 => github.com/fork/mod v1.0.5
	github.com/local/mod => ./local-mod
) // end replace
`;
        const deps = parseGoMod(goMod, "liria24/voicett");
        const byName = new Map(deps.map((d) => [d.name, d]));

        expect(byName.has("github.com/orig/mod")).toBe(false);
        expect(byName.get("github.com/fork/mod")?.currentVersion).toBe("v1.0.5");
        expect(byName.has("github.com/local/mod")).toBe(false);
        expect(byName.get("github.com/kept/mod")?.currentVersion).toBe("v2.3.4");
    });

    test("optimizes parseCratesIndexLatest scanning from end while preserving backports and skipping yanked (WP-M06)", () => {
        const lines: string[] = [];
        for (let i = 1; i <= 200; i++) {
            lines.push(
                JSON.stringify({
                    name: "bigcrate",
                    vers: `1.0.${i}`,
                    deps: [{ name: "dep", req: "^1.0" }],
                    yanked: false,
                }),
            );
        }
        // Higher major version followed by a maintenance backport and a yanked release at tail.
        lines.push(
            JSON.stringify({ name: "bigcrate", vers: "2.1.0", yanked: false }),
            JSON.stringify({ name: "bigcrate", vers: "1.0.201", yanked: false }),
            JSON.stringify({ name: "bigcrate", vers: "2.2.0", yanked: true }),
            "{malformed json line",
        );

        expect(parseCratesIndexLatest(lines.join("\n"))).toBe("2.1.0");
    });

    test("prioritizes OSV detail fetches deterministically (direct & newer first) before MAX_OSV_DETAIL_FETCHES cap (WB-M12)", async () => {
        const deps = Array.from({ length: 12 }, (_, idx) => ({
            repo: "liria24/voicett",
            manifest: "go.mod",
            ecosystem: "go" as const,
            name: `example.com/pkg${idx}`,
            section: idx === 11 ? ("direct" as const) : ("indirect" as const),
            currentSpec: "v1.0.0",
            currentVersion: "v1.0.0",
        }));

        const fetchedDetailIds: string[] = [];
        const mockFetch: FetchLike = async (input, init) => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url === "https://api.osv.dev/v1/querybatch") {
                const payload = JSON.parse(String(init?.body)) as { queries: unknown[] };
                return new Response(
                    JSON.stringify({
                        results: payload.queries.map((_, idx) => ({
                            vulns: [
                                {
                                    id: `GO-2026-${String(idx).padStart(4, "0")}`,
                                    modified: `2026-12-${String(10 + idx).padStart(2, "0")}T00:00:00Z`,
                                },
                            ],
                        })),
                    }),
                    { status: 200 },
                );
            }
            const id = decodeURIComponent(url.split("/").pop() ?? "");
            fetchedDetailIds.push(id);
            return new Response(
                JSON.stringify({
                    id,
                    summary: `Advisory ${id}`,
                    severity: [
                        { type: "CVSS_V3", score: "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H" },
                    ],
                }),
                { status: 200 },
            );
        };

        const res = await queryOsvVulnerabilities(deps, mockFetch, {
            nowMs: Date.parse("2026-12-23T12:00:00Z"),
            maxDetailFetches: 10,
        });
        expect(fetchedDetailIds.length).toBe(10);
        // Direct dependency (#11, newest) MUST be fetched even though it was last in input order.
        expect(fetchedDetailIds).toContain("GO-2026-0011");
        // Oldest indirect advisories (#0 and #1) are the ones capped.
        expect(fetchedDetailIds).not.toContain("GO-2026-0000");
        expect(fetchedDetailIds).not.toContain("GO-2026-0001");
        expect(res.alerts.find((a) => a.advisory_ids.includes("GO-2026-0011"))?.severity).toBe(
            "critical",
        );
        expect(res.status.incomplete).toBe(true);
        expect(res.status.detail).toContain("Detail lookup capped");
    });

    test("deduplicates aliased OSV advisories keeping highest severity and marks incomplete on detail HTTP failure", async () => {
        const deps = [
            {
                repo: "liry24/voicevox_core",
                manifest: "Cargo.toml",
                ecosystem: "cargo" as const,
                name: "zip",
                section: "direct" as const,
                currentSpec: "0.6.3",
                currentVersion: "0.6.3",
            },
        ];

        const mockFetch: FetchLike = async (input) => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url === "https://api.osv.dev/v1/querybatch") {
                return new Response(
                    JSON.stringify({
                        results: [
                            {
                                vulns: [
                                    { id: "RUSTSEC-2026-0548", modified: "2026-10-29T00:00:00Z" },
                                    { id: "GHSA-m665-v7pm-7grj", modified: "2026-10-28T00:00:00Z" },
                                    { id: "RUSTSEC-2026-0999", modified: "2026-10-27T00:00:00Z" },
                                ],
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }
            if (url.endsWith("/RUSTSEC-2026-0548")) {
                return new Response(
                    JSON.stringify({
                        id: "RUSTSEC-2026-0548",
                        aliases: ["CVE-2026-115905", "GHSA-m665-v7pm-7grj"],
                        summary: "RustSec summary without CVSS",
                    }),
                    { status: 200 },
                );
            }
            if (url.endsWith("/GHSA-m665-v7pm-7grj")) {
                return new Response(
                    JSON.stringify({
                        id: "GHSA-m665-v7pm-7grj",
                        aliases: ["CVE-2026-115905", "RUSTSEC-2026-0548"],
                        summary: "zip: Zip Cloaking RCE",
                        database_specific: { severity: "CRITICAL" },
                        affected: [
                            {
                                package: { name: "zip" },
                                ranges: [{ events: [{ fixed: "9.0.5" }] }],
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }
            return new Response("upstream error", { status: 503 });
        };

        const res = await queryOsvVulnerabilities(deps, mockFetch, {
            nowMs: Date.parse("2026-12-25T12:00:00Z"),
        });

        expect(res.status.status).toBe("ok");
        expect(res.status.incomplete).toBe(true);
        expect(res.status.detail).toContain("Detail lookup failed for 1");
        // RUSTSEC-2026-0548 and GHSA-m665-v7pm-7grj merged into one critical alert.
        expect(res.alerts.length).toBe(2);
        const merged = res.alerts.find((a) => a.advisory_ids.includes("GHSA-M665-V7PM-7GRJ"));
        expect(merged?.severity).toBe("critical");
        expect(merged?.fixed_version).toBe("9.0.5");
        expect(merged?.advisory_ids).toEqual([
            "GHSA-M665-V7PM-7GRJ",
            "CVE-2026-115905",
            "RUSTSEC-2026-0548",
        ]);
    });

    test("prefers detail-enriched low advisory over failed medium stub and merges 3-way transitive alias chains", async () => {
        const deps = [
            {
                repo: "liry24/voicevox_core",
                manifest: "Cargo.toml",
                ecosystem: "cargo" as const,
                name: "zip",
                section: "direct" as const,
                currentSpec: "0.6.3",
                currentVersion: "0.6.3",
            },
        ];

        const mockFetch: FetchLike = async (input) => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url === "https://api.osv.dev/v1/querybatch") {
                return new Response(
                    JSON.stringify({
                        results: [
                            {
                                vulns: [
                                    // Low detailed advisory + failed medium stub sharing an alias
                                    { id: "GHSA-aaaa-1111-2222", modified: "2026-10-20T00:00:00Z" },
                                    { id: "RUSTSEC-2026-0111", modified: "2026-10-21T00:00:00Z" },
                                    // 3-way transitive bridge: A=[GHSA-1], B=[RUSTSEC-2], C=[GHSA-1, CVE-9, RUSTSEC-2]
                                    { id: "GHSA-bbbb-3333-4444", modified: "2026-10-25T00:00:00Z" },
                                    { id: "RUSTSEC-2026-0222", modified: "2026-10-24T00:00:00Z" },
                                    { id: "CVE-2026-999999", modified: "2026-10-23T00:00:00Z" },
                                ],
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }
            if (url.endsWith("/GHSA-aaaa-1111-2222")) {
                return new Response(
                    JSON.stringify({
                        id: "GHSA-aaaa-1111-2222",
                        aliases: ["RUSTSEC-2026-0111"],
                        summary: "Low-impact detail-enriched advisory",
                        database_specific: { severity: "LOW" },
                    }),
                    { status: 200 },
                );
            }
            if (url.endsWith("/RUSTSEC-2026-0111")) {
                return new Response("upstream timeout", { status: 503 });
            }
            if (url.endsWith("/GHSA-bbbb-3333-4444")) {
                return new Response(
                    JSON.stringify({
                        id: "GHSA-bbbb-3333-4444",
                        summary: "Secondary GHSA medium",
                        database_specific: { severity: "MODERATE" },
                    }),
                    { status: 200 },
                );
            }
            if (url.endsWith("/RUSTSEC-2026-0222")) {
                return new Response(
                    JSON.stringify({
                        id: "RUSTSEC-2026-0222",
                        summary: "Primary RUSTSEC critical",
                        database_specific: { severity: "CRITICAL" },
                        affected: [
                            {
                                package: { name: "zip" },
                                ranges: [{ events: [{ fixed: "9.1.0" }] }],
                            },
                        ],
                    }),
                    { status: 200 },
                );
            }
            if (url.endsWith("/CVE-2026-999999")) {
                return new Response(
                    JSON.stringify({
                        id: "CVE-2026-999999",
                        aliases: ["GHSA-bbbb-3333-4444", "RUSTSEC-2026-0222"],
                        summary: "Bridging CVE record",
                        database_specific: { severity: "LOW" },
                    }),
                    { status: 200 },
                );
            }
            return new Response("not found", { status: 404 });
        };

        const res = await queryOsvVulnerabilities(deps, mockFetch, {
            nowMs: Date.parse("2026-12-25T12:00:00Z"),
        });

        expect(res.alerts.length).toBe(2);
        const lowMerged = res.alerts.find((a) => a.advisory_ids.includes("GHSA-AAAA-1111-2222"));
        expect(lowMerged?.severity).toBe("low");
        expect(lowMerged?.title).toBe("Low-impact detail-enriched advisory");
        expect(lowMerged?.advisory_ids).toEqual(["GHSA-AAAA-1111-2222", "RUSTSEC-2026-0111"]);

        // Even though GHSA- appears before RUSTSEC- in the bridging CVE's canonical advisory_ids,
        // the critical RUSTSEC entry must remain primary without silently downgrading to medium.
        const bridged = res.alerts.find((a) => a.advisory_ids.includes("GHSA-BBBB-3333-4444"));
        expect(bridged?.severity).toBe("critical");
        expect(bridged?.title).toBe("Primary RUSTSEC critical");
        expect(bridged?.fixed_version).toBe("9.1.0");
        expect(bridged?.advisory_ids).toEqual([
            "GHSA-BBBB-3333-4444",
            "CVE-2026-999999",
            "RUSTSEC-2026-0222",
        ]);
    });

    test("enforces combined subrequest budget, negative-caches 404s, preserves Edge Cache expiresAt, and caps memory size (WP-H01/M08/M09/WB-L08)", async () => {
        const edgeStore = new Map<string, Response>();
        let edgeMatches = 0;
        let edgePuts = 0;
        const mockEdgeCache = {
            async match(req: RequestInfo | URL) {
                edgeMatches++;
                const key = typeof req === "string" ? req : req instanceof URL ? req.href : req.url;
                const hit = edgeStore.get(key);
                return hit ? hit.clone() : undefined;
            },
            async put(req: RequestInfo | URL, res: Response) {
                edgePuts++;
                const key = typeof req === "string" ? req : req instanceof URL ? req.href : req.url;
                edgeStore.set(key, res.clone());
            },
            async delete(req: RequestInfo | URL) {
                const key = typeof req === "string" ? req : req instanceof URL ? req.href : req.url;
                return edgeStore.delete(key);
            },
        } as unknown as Cache;

        // 1. SubrequestBudget bounds combined external fetch + Edge Cache calls cleanly.
        const pkgDeps: Record<string, string> = {};
        for (let i = 0; i < 15; i++) {
            pkgDeps[`pkg-${i}`] = "1.0.0";
        }
        const pkgManifestJson = JSON.stringify({ dependencies: pkgDeps });

        let externalFetches = 0;
        let pkg0Fetches = 0;
        let pkg1Fetches = 0;
        const registryFetch: FetchLike = async (input) => {
            externalFetches++;
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url === "https://api.osv.dev/v1/querybatch") {
                return new Response(JSON.stringify({ results: [] }), { status: 200 });
            }
            if (url.includes("pkg-0/latest")) {
                pkg0Fetches++;
                return new Response("not found", { status: 404 });
            }
            if (url.includes("pkg-1/latest")) {
                pkg1Fetches++;
                return new Response("server error", { status: 500 });
            }
            return new Response(JSON.stringify({ version: "1.1.0" }), { status: 200 });
        };
        const mockFetch = createManifestFetchStub(
            { "liria24/voicett": { rootPkg: pkgManifestJson } },
            registryFetch,
            {
                onGraphql: () => {
                    externalFetches++;
                },
            },
        );

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const singleRepoEnv = await createTestEnv({ FORGES_GITHUB_REPOS: "liria24/voicett" });
        const budgeted = await fetchSourceControlPackagesSnapshot(singleRepoEnv, {
            nowMs,
            fetchImpl: mockFetch,
            edgeCache: mockEdgeCache,
            maxSubrequests: 14,
            refresh: true,
        });
        expect(budgeted.truncated_lookups).toBe(true);
        // Combined subrequests (manifest GraphQL + OSV + registry + edge match + edge put) stays strictly <= 14.
        expect(externalFetches + edgeMatches + edgePuts).toBeLessThanOrEqual(14);
        // pkg-0 (404) is negative-cached for 1h, while pkg-1 (500) is NOT negative-cached.
        expect(pkg0Fetches).toBe(1);
        expect(pkg1Fetches).toBe(1);

        await fetchSourceControlPackagesSnapshot(singleRepoEnv, {
            nowMs: nowMs + 10 * 60 * 1000, // 10m < 1h negative TTL
            fetchImpl: mockFetch,
            edgeCache: mockEdgeCache,
            maxRegistryLookups: 5,
            maxSubrequests: 40,
            refresh: true,
        });
        expect(pkg0Fetches).toBe(1); // Still negative-cached!
        expect(pkg1Fetches).toBe(2); // 500 error was NOT negative-cached!

        // After 1h negative TTL expires, pkg-0 (404) is re-queried.
        await fetchSourceControlPackagesSnapshot(singleRepoEnv, {
            nowMs: nowMs + REGISTRY_NEGATIVE_CACHE_TTL_MS + 1_000,
            fetchImpl: mockFetch,
            edgeCache: mockEdgeCache,
            maxRegistryLookups: 5,
            maxSubrequests: 40,
            refresh: true,
        });
        expect(pkg0Fetches).toBe(2);

        // 2. Edge Cache hit preserves original expiresAt AND enforces MAX_REGISTRY_MEMORY_ENTRIES cap (VW-P01 / WB-L08).
        resetPackageAuditCacheForTest();
        const manyDeps: Record<string, string> = {};
        const shortExpiry = nowMs + 5_000;
        for (let i = 0; i < MAX_REGISTRY_MEMORY_ENTRIES + 20; i++) {
            const name = `edge-pkg-${i}`;
            manyDeps[name] = "1.0.0";
            edgeStore.set(
                `https://voicett.liria.me/__internal-cache/source-control-v3/registry-latest/${encodeURIComponent(`npm:${name}`)}`,
                new Response(
                    JSON.stringify({ value: { latestVersion: "1.2.0" }, expiresAt: shortExpiry }),
                    { status: 200 },
                ),
            );
        }
        const bigFetch = createManifestFetchStub(
            { "liria24/voicett": { rootPkg: JSON.stringify({ dependencies: manyDeps }) } },
            registryFetch,
        );
        await fetchSourceControlPackagesSnapshot(singleRepoEnv, {
            nowMs,
            fetchImpl: bigFetch,
            edgeCache: mockEdgeCache,
            maxRegistryLookups: MAX_REGISTRY_MEMORY_ENTRIES + 20,
            maxSubrequests: 2000,
            refresh: true,
        });
        expect(getPackageAuditMemoryCacheSizesForTest().registryItems).toBeLessThanOrEqual(
            MAX_REGISTRY_MEMORY_ENTRIES,
        );

        // Original shortExpiry (nowMs + 5_000) is honored, NOT extended to nowMs + 6h.
        let refetchedAfterShortExpiry = false;
        const expiryCheckFetch = createManifestFetchStub(
            {
                "liria24/voicett": {
                    rootPkg: JSON.stringify({
                        dependencies: {
                            [`edge-pkg-${MAX_REGISTRY_MEMORY_ENTRIES + 19}`]: "1.0.0",
                        },
                    }),
                },
            },
            async (input) => {
                const url =
                    typeof input === "string"
                        ? input
                        : input instanceof URL
                          ? input.href
                          : input.url;
                if (url === "https://api.osv.dev/v1/querybatch") {
                    return new Response(JSON.stringify({ results: [] }), { status: 200 });
                }
                refetchedAfterShortExpiry = true;
                return new Response(JSON.stringify({ version: "1.3.0" }), { status: 200 });
            },
        );
        await fetchSourceControlPackagesSnapshot(singleRepoEnv, {
            nowMs: shortExpiry + 1_000,
            fetchImpl: expiryCheckFetch,
            edgeCache: mockEdgeCache,
            refresh: true,
        });
        expect(refetchedAfterShortExpiry).toBe(true);

        const b = new SubrequestBudget(5);
        expect(b.tryConsume(3)).toBe(true);
        expect(b.tryConsume(3)).toBe(false);
        expect(b.remaining).toBe(2);
    });

    test("does not trigger background revalidation on cache-only stale read unless revalidate: true (WP-H04) and recalculates filtered summary (WB-M15)", async () => {
        const testEnv = await createTestEnv();
        const mockFetch = createManifestFetchStub(
            {
                "liria24/voicett": { goMod: SAMPLE_GO_MOD },
                "liry24/voicevox_core": { cargoToml: SAMPLE_CARGO_TOML },
            },
            async (input, init) => {
                const url =
                    typeof input === "string"
                        ? input
                        : input instanceof URL
                          ? input.href
                          : input.url;
                if (url === "https://api.osv.dev/v1/querybatch") {
                    const payload = JSON.parse(String(init?.body)) as {
                        queries: Array<{ package: { name: string } }>;
                    };
                    return new Response(
                        JSON.stringify({
                            results: payload.queries.map((q) =>
                                q.package.name === "anyhow"
                                    ? { vulns: [{ id: "RUSTSEC-2026-0001" }] }
                                    : {},
                            ),
                        }),
                        { status: 200 },
                    );
                }
                if (url.includes("/v1/vulns/")) {
                    return new Response(
                        JSON.stringify({
                            id: "RUSTSEC-2026-0001",
                            database_specific: { severity: "HIGH" },
                        }),
                        { status: 200 },
                    );
                }
                if (url.includes("proxy.golang.org")) {
                    return new Response(JSON.stringify({ Version: "v2.0.0" }), { status: 200 });
                }
                return new Response(
                    JSON.stringify({ name: "anyhow", vers: "1.0.99", yanked: false }),
                    {
                        status: 200,
                    },
                );
            },
        );

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const snap = await fetchSourceControlPackagesSnapshot(testEnv, {
            nowMs,
            fetchImpl: mockFetch,
        });

        // WB-M15: Filtering by repo & outdated_only recalculates summary and osv_status.count.
        const filtered = filterPackageUpdatesSnapshot(snap, {
            repo: "liria24/voicett",
            outdatedOnly: true,
        });
        expect(filtered.repos).toEqual(["liria24/voicett"]);
        expect(filtered.osv_alerts.length).toBe(0);
        expect(filtered.osv_status.count).toBe(0);
        expect(filtered.summary.osv_vulnerabilities).toBe(0);
        expect(filtered.summary.total_direct).toBe(filtered.dependencies.length);
        expect(filtered.summary.outdated).toBe(filtered.dependencies.length);
        expect(filtered.summary.total_direct).toBeLessThan(snap.summary.total_direct);

        // WP-H04: Stale read via readCachedSourceControlPackagesSnapshot does NOT trigger waitUntil by default.
        let scheduledBackground = 0;
        const staleHit = await readCachedSourceControlPackagesSnapshot(testEnv, {
            nowMs: nowMs + 7 * 60 * 60 * 1000, // stale (>6h, <48h)
            waitUntil: () => {
                scheduledBackground++;
            },
        });
        expect(staleHit?.stale).toBe(true);
        expect(scheduledBackground).toBe(0);

        // WB-L10: sortSecurityAlertsBySeverity handles invalid created_at safely without NaN.
        const sorted = sortSecurityAlertsBySeverity([
            {
                id: "a",
                advisory_ids: [],
                source: "osv",
                kind: "dependency",
                severity: "high",
                state: "open",
                title: "Invalid date",
                created_at: "not-a-date",
            },
            {
                id: "b",
                advisory_ids: [],
                source: "osv",
                kind: "dependency",
                severity: "high",
                state: "open",
                title: "Valid newer date",
                created_at: "2026-12-23T00:00:00Z",
            },
        ]);
        expect(sorted[0]?.id).toBe("b");
        expect(sorted[1]?.id).toBe("a");
    });

    test("surfaces GraphQL manifest errors and records full owner/name/path in manifests_read (WB-M11)", async () => {
        const env = await createTestEnv({ FORGES_GITHUB_REPOS: "liria24/voicett" });
        const mockFetch: FetchLike = async (input) => {
            const url =
                typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
            if (url.includes("/access_tokens")) {
                return new Response(
                    JSON.stringify({ token: "ghs_test", expires_at: "2026-12-23T14:00:00Z" }),
                    { status: 201 },
                );
            }
            if (url === "https://api.github.com/graphql") {
                return new Response(
                    JSON.stringify({
                        data: {
                            r0: {
                                goMod: { text: SAMPLE_GO_MOD },
                            },
                        },
                        errors: [{ message: "Partial GraphQL error" }],
                    }),
                    { status: 200 },
                );
            }
            if (url === "https://api.osv.dev/v1/querybatch") {
                return new Response(JSON.stringify({ results: [] }), { status: 200 });
            }
            return new Response(JSON.stringify({ Version: "v1.5.3" }), { status: 200 });
        };

        const snap = await fetchSourceControlPackagesSnapshot(env, {
            nowMs: Date.parse("2026-12-23T12:00:00Z"),
            fetchImpl: mockFetch,
            maxRegistryLookups: 0,
        });
        expect(snap.manifests_read).toEqual(["liria24/voicett/go.mod"]);
        expect(snap.error).toContain("partial errors");
    });
});
