import { beforeEach, describe, expect, test } from "bun:test";
import { fake } from "forges/fake";
import type { EnvRecord } from "../server/utils/env";
import {
    classifyPackageUpdate,
    cratesIndexPath,
    escapeGoModulePath,
    fetchSourceControlPackagesSnapshot,
    parseCargoToml,
    parseCratesIndexLatest,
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

const TEST_ENV: EnvRecord = {
    FORGES_GITHUB_APP_ID: "123456",
    FORGES_GITHUB_PRIVATE_KEY:
        "-----BEGIN PRIVATE KEY-----\nMIIBVQIBADANBgkqhkiG9w0BAQEFAASCAT8wggE7AgEAAkEA\n-----END PRIVATE KEY-----",
    FORGES_GITHUB_INSTALLATION_ID: "987654",
    FORGES_GITHUB_REPOS: "liria24/voicett,liry24/voicevox_core",
};

describe("Package audit & OSV.dev scanner (Go, npm, Cargo)", () => {
    beforeEach(() => {
        resetPackageAuditCacheForTest();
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
        const provider = fake({
            seed: {
                repos: [{ repo: "liria24/voicett" }, { repo: "liry24/voicevox_core" }],
                files: [
                    { repo: "liria24/voicett", path: "go.mod", content: SAMPLE_GO_MOD },
                    { repo: "liria24/voicett", path: "package.json", content: SAMPLE_ROOT_PKG },
                    { repo: "liria24/voicett", path: "web/package.json", content: SAMPLE_WEB_PKG },
                    { repo: "liry24/voicevox_core", path: "Cargo.toml", content: SAMPLE_CARGO_TOML },
                ],
            },
        });

        let osvEcosystems: string[] = [];
        let fetchCalls = 0;
        const mockFetch: FetchLike = async (input, init) => {
            fetchCalls++;
            const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;

            if (url === "https://api.osv.dev/v1/querybatch") {
                const payload = JSON.parse(String(init?.body)) as {
                    queries: Array<{ package: { name: string; ecosystem: string }; version: string }>;
                };
                osvEcosystems = Array.from(new Set(payload.queries.map((q) => q.package.ecosystem)));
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
                return new Response(JSON.stringify({ name: "anyhow", vers: "1.0.100", yanked: false }), {
                    status: 200,
                });
            }
            if (url.includes("index.crates.io/as/yn/async_zip")) {
                return new Response(JSON.stringify({ name: "async_zip", vers: "0.0.17", yanked: false }), {
                    status: 200,
                });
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

        const nowMs = Date.parse("2026-12-23T12:00:00Z");
        const snap = await fetchSourceControlPackagesSnapshot(TEST_ENV, {
            nowMs,
            provider,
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
        const cached = await fetchSourceControlPackagesSnapshot(TEST_ENV, {
            nowMs: nowMs + 60_000,
            provider,
            fetchImpl: mockFetch,
        });
        expect(cached.cached).toBe(true);
        expect(fetchCalls).toBe(callsAfterFirst);
    });
});
