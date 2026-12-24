import type { ForgeProvider } from "forges";

import { isRecord } from "../env";
import { escapeGraphqlString, fetchJsonWithTimeout } from "../http-client";
import { SOURCE_CONTROL_USER_AGENT } from "../source-control/config";
import type { RepoSlug, SourceControlConfig } from "../source-control/config";
import { getCachedInstallationToken, makeRepoRef } from "../source-control/github-auth";
import type { FetchLike } from "../voicett/transport";
import { SWR_WRITE_SUBREQUEST_RESERVE } from "./budget-cache";
import type { SubrequestBudget } from "./budget-cache";
import { parseCargoToml, parseGoMod, parsePackageJson } from "./manifest-parsers";
import type { ParsedManifestDependency } from "./manifest-parsers";

const GITHUB_MANIFEST_TIMEOUT_MS = 10_000;
const USER_AGENT_HEADERS = { "user-agent": SOURCE_CONTROL_USER_AGENT };

const MANIFEST_SPECS = [
    { path: "go.mod", alias: "goMod", kind: "gomod" },
    { path: "package.json", alias: "rootPkg", kind: "packagejson" },
    { path: "web/package.json", alias: "webPkg", kind: "packagejson" },
    { path: "Cargo.toml", alias: "cargoToml", kind: "cargotoml" },
] as const;

export interface ManifestReadResult {
    manifestsRead: string[];
    parsed: ParsedManifestDependency[];
    errors: string[];
}

export async function fetchRepoManifestsViaGraphQL(
    config: SourceControlConfig,
    nowMs: number,
    fetchImpl: FetchLike,
    waitUntil?: (promise: Promise<unknown>) => void,
    budget?: SubrequestBudget,
): Promise<ManifestReadResult> {
    const manifestsRead: string[] = [];
    const parsed: ParsedManifestDependency[] = [];
    const errors: string[] = [];

    const reposByOwner = new Map<string, RepoSlug[]>();
    for (const repo of config.repos) {
        const key = repo.owner.toLowerCase();
        const list = reposByOwner.get(key) ?? [];
        list.push(repo);
        reposByOwner.set(key, list);
    }

    await Promise.all(
        Array.from(reposByOwner.values()).map(async (ownerRepos) => {
            const firstRepo = ownerRepos[0]!;
            let token: string;
            try {
                token = await getCachedInstallationToken(config, {
                    fetchImpl,
                    waitUntil,
                    nowMs,
                    repo: firstRepo,
                });
            } catch (err) {
                console.warn("[package-audit] GitHub auth failed", firstRepo.owner, err);
                errors.push(`${firstRepo.owner}: authentication failed`);
                return;
            }

            if (budget && !budget.tryConsume(1, SWR_WRITE_SUBREQUEST_RESERVE)) {
                errors.push(`${firstRepo.owner}: manifest query skipped to stay within budget`);
                return;
            }

            const repoBlocks = ownerRepos
                .map((repo, idx) => {
                    const objFields = MANIFEST_SPECS.map(
                        (spec) =>
                            `    ${spec.alias}: object(expression: "HEAD:${spec.path}") { ... on Blob { text } }`,
                    ).join("\n");
                    return `  r${idx}: repository(owner: "${escapeGraphqlString(repo.owner)}", name: "${escapeGraphqlString(repo.name)}") {\n${objFields}\n  }`;
                })
                .join("\n");

            const query = `query PackageManifestsBatch {\n${repoBlocks}\n}`;
            const res = await fetchJsonWithTimeout(
                fetchImpl,
                "https://api.github.com/graphql",
                {
                    method: "POST",
                    headers: {
                        Accept: "application/vnd.github+json",
                        Authorization: `Bearer ${token}`,
                        "Content-Type": "application/json",
                    },
                    body: JSON.stringify({ query }),
                },
                GITHUB_MANIFEST_TIMEOUT_MS,
                { defaultHeaders: USER_AGENT_HEADERS },
            ).catch((err: unknown) => {
                console.warn(
                    "[package-audit] manifest GraphQL request failed",
                    firstRepo.owner,
                    err,
                );
                return {
                    ok: false,
                    status: 0,
                    headers: new Headers(),
                    data: null,
                };
            });

            if (!res.ok || !isRecord(res.data)) {
                errors.push(
                    res.status > 0
                        ? `${firstRepo.owner}: manifest fetch HTTP ${res.status}`
                        : `${firstRepo.owner}: manifest query failed`,
                );
                return;
            }
            if (Array.isArray(res.data.errors) && res.data.errors.length > 0) {
                console.warn(
                    "[package-audit] manifest GraphQL errors",
                    firstRepo.owner,
                    res.data.errors,
                );
                errors.push(`${firstRepo.owner}: GitHub GraphQL returned partial errors`);
            }
            const data = isRecord(res.data.data) ? res.data.data : null;
            if (!data) {
                return;
            }

            for (let i = 0; i < ownerRepos.length; i++) {
                const repo = ownerRepos[i]!;
                const rawRepoNode = data[`r${i}`];
                if (!isRecord(rawRepoNode)) {
                    continue;
                }
                for (const spec of MANIFEST_SPECS) {
                    const rawBlob = rawRepoNode[spec.alias];
                    if (!isRecord(rawBlob) || typeof rawBlob.text !== "string") {
                        continue;
                    }
                    manifestsRead.push(`${repo.fullName}/${spec.path}`);
                    if (spec.kind === "gomod") {
                        parsed.push(...parseGoMod(rawBlob.text, repo.fullName));
                    } else if (spec.kind === "cargotoml") {
                        parsed.push(...parseCargoToml(rawBlob.text, spec.path, repo.fullName));
                    } else {
                        parsed.push(...parsePackageJson(rawBlob.text, spec.path, repo.fullName));
                    }
                }
            }
        }),
    );

    return { manifestsRead, parsed, errors };
}

export async function fetchRepoManifestsViaProvider(
    config: SourceControlConfig,
    provider: ForgeProvider,
): Promise<ManifestReadResult> {
    const manifestsRead: string[] = [];
    const parsed: ParsedManifestDependency[] = [];
    const errors: string[] = [];

    const tasks = config.repos.flatMap((repo) => {
        const repoRef = makeRepoRef(provider, repo.owner, repo.name);
        return MANIFEST_SPECS.map(async (spec) => {
            try {
                const file = await provider.contents.getFile(repoRef, spec.path, {
                    as: "text",
                    metadata: false,
                });
                if (file.encoding === "utf-8") {
                    return { repo, spec, content: file.content };
                }
                return null;
            } catch {
                return null;
            }
        });
    });

    const settled = await Promise.all(tasks);
    for (const hit of settled) {
        if (!hit) {
            continue;
        }
        manifestsRead.push(`${hit.repo.fullName}/${hit.spec.path}`);
        if (hit.spec.kind === "gomod") {
            parsed.push(...parseGoMod(hit.content, hit.repo.fullName));
        } else if (hit.spec.kind === "cargotoml") {
            parsed.push(...parseCargoToml(hit.content, hit.spec.path, hit.repo.fullName));
        } else {
            parsed.push(...parsePackageJson(hit.content, hit.spec.path, hit.repo.fullName));
        }
    }

    return { manifestsRead, parsed, errors };
}
