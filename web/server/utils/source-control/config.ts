import type { SourceControlThreadState } from "../../../shared/types/source-control";
import { readEnvCsv, readEnvString } from "../env";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";

export const DEFAULT_SOURCE_CONTROL_REPO = "liria24/voicett";
export const DEFAULT_SOURCE_CONTROL_REPOS = [
    "liria24/voicett",
    "liry24/voicevox-go",
    "liry24/voicevox_core",
] as const;

export const SOURCE_CONTROL_CACHE_TTL_MS = 120_000;
export const SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS = 25_000;
export const SOURCE_CONTROL_STALE_GRACE_MS = 24 * 60 * 60 * 1000;
export const SOURCE_CONTROL_USER_AGENT = "voicett-admin/1.0 (+https://voicett.liria.me)";
export const SOURCE_CONTROL_TIMEOUT_MS = 10_000;
export const SOURCE_CONTROL_CACHE_PREFIX = "/__internal-cache/source-control-v3";

export interface RepoSlug {
    owner: string;
    name: string;
    fullName: string;
}

export class SourceControlError extends Error {
    readonly status: number;
    readonly code: string;

    constructor(status: number, code: string, message: string) {
        super(message);
        this.name = "SourceControlError";
        this.status = status;
        this.code = code;
    }
}

export interface SourceControlConfig {
    configured: boolean;
    missingEnv: string[];
    error?: string;
    repoOwner: string;
    repoName: string;
    repoFullName: string;
    repos: RepoSlug[];
    appId?: number;
    privateKey?: string;
    installationId?: number;
    readOnly: boolean;
}

function parsePositiveInt(raw: string | undefined): number | undefined {
    if (!raw || !/^\d+$/.test(raw)) {
        return undefined;
    }
    const parsed = Number.parseInt(raw, 10);
    if (!Number.isSafeInteger(parsed) || parsed <= 0) {
        return undefined;
    }
    return parsed;
}

export function normalizePrivateKeyPem(raw: string): string {
    let trimmed = raw.trim();
    if (
        (trimmed.startsWith('"') && trimmed.endsWith('"')) ||
        (trimmed.startsWith("'") && trimmed.endsWith("'"))
    ) {
        trimmed = trimmed.slice(1, -1).trim();
    }
    return trimmed
        .replaceAll(String.raw`\r\n`, "\n")
        .replaceAll(String.raw`\n`, "\n")
        .replaceAll("\r\n", "\n");
}

function parseRepoSlug(raw: string | undefined): {
    owner: string;
    name: string;
    fullName: string;
    valid: boolean;
} {
    const candidate = (raw ?? DEFAULT_SOURCE_CONTROL_REPO).trim();
    const parts = candidate.split("/");
    if (
        parts.length === 2 &&
        parts[0] &&
        parts[1] &&
        /^[A-Za-z0-9._-]+$/.test(parts[0]) &&
        /^[A-Za-z0-9._-]+$/.test(parts[1])
    ) {
        return {
            owner: parts[0],
            name: parts[1],
            fullName: `${parts[0]}/${parts[1]}`,
            valid: true,
        };
    }
    const [fallbackOwner, fallbackName] = DEFAULT_SOURCE_CONTROL_REPO.split("/") as [
        string,
        string,
    ];
    return {
        owner: fallbackOwner,
        name: fallbackName,
        fullName: DEFAULT_SOURCE_CONTROL_REPO,
        valid: false,
    };
}

function parseReadOnlyFlag(raw: string | undefined): boolean {
    if (!raw) {
        return false;
    }
    const normalized = raw.trim().toLowerCase();
    return normalized === "1" || normalized === "true" || normalized === "yes";
}

function resolveConfiguredRepos(env: EnvRecord): {
    primary: RepoSlug;
    repos: RepoSlug[];
    error?: string;
} {
    const rawSingle = readEnvString(env, "FORGES_GITHUB_REPO");
    const rawList = readEnvCsv(env, "FORGES_GITHUB_REPOS");

    const primaryParsed = parseRepoSlug(rawSingle ?? rawList[0] ?? DEFAULT_SOURCE_CONTROL_REPO);
    if (!primaryParsed.valid) {
        return {
            primary: {
                owner: primaryParsed.owner,
                name: primaryParsed.name,
                fullName: primaryParsed.fullName,
            },
            repos: [
                {
                    owner: primaryParsed.owner,
                    name: primaryParsed.name,
                    fullName: primaryParsed.fullName,
                },
            ],
            error: "FORGES_GITHUB_REPO must be formatted as owner/name.",
        };
    }

    const candidates: string[] =
        rawList.length > 0
            ? rawSingle
                ? [primaryParsed.fullName, ...rawList]
                : rawList
            : !rawSingle || primaryParsed.fullName.toLowerCase() === DEFAULT_SOURCE_CONTROL_REPO
              ? [...DEFAULT_SOURCE_CONTROL_REPOS]
              : [primaryParsed.fullName];

    const repos: RepoSlug[] = [];
    const seen = new Set<string>();
    for (const entry of candidates) {
        const parsed = parseRepoSlug(entry);
        if (!parsed.valid) {
            return {
                primary: {
                    owner: primaryParsed.owner,
                    name: primaryParsed.name,
                    fullName: primaryParsed.fullName,
                },
                repos: [],
                error: `Invalid repository slug in FORGES_GITHUB_REPOS: "${entry}".`,
            };
        }
        const key = parsed.fullName.toLowerCase();
        if (!seen.has(key)) {
            seen.add(key);
            repos.push({
                owner: parsed.owner,
                name: parsed.name,
                fullName: parsed.fullName,
            });
        }
    }

    return {
        primary: repos[0] ?? {
            owner: primaryParsed.owner,
            name: primaryParsed.name,
            fullName: primaryParsed.fullName,
        },
        repos,
    };
}

export function resolveSourceControlConfig(env: EnvRecord): SourceControlConfig {
    const resolvedRepos = resolveConfiguredRepos(env);
    const readOnly = parseReadOnlyFlag(readEnvString(env, "FORGES_GITHUB_READ_ONLY"));

    const rawAppId =
        readEnvString(env, "VITEHUB_GITHUB_APP_ID") ?? readEnvString(env, "FORGES_GITHUB_APP_ID");
    const rawPrivateKey =
        readEnvString(env, "VITEHUB_GITHUB_PRIVATE_KEY") ??
        readEnvString(env, "FORGES_GITHUB_PRIVATE_KEY");
    const rawInstallationId =
        readEnvString(env, "VITEHUB_GITHUB_INSTALLATION_ID") ??
        readEnvString(env, "FORGES_GITHUB_INSTALLATION_ID");

    const missingEnv: string[] = [];
    if (!rawAppId) {
        missingEnv.push("FORGES_GITHUB_APP_ID");
    }
    if (!rawPrivateKey) {
        missingEnv.push("FORGES_GITHUB_PRIVATE_KEY");
    }
    if (!rawInstallationId) {
        missingEnv.push("FORGES_GITHUB_INSTALLATION_ID");
    }

    if (resolvedRepos.error) {
        return {
            configured: false,
            missingEnv,
            error: resolvedRepos.error,
            repoOwner: resolvedRepos.primary.owner,
            repoName: resolvedRepos.primary.name,
            repoFullName: resolvedRepos.primary.fullName,
            repos: resolvedRepos.repos,
            readOnly,
        };
    }

    if (missingEnv.length > 0) {
        return {
            configured: false,
            missingEnv,
            error: `Missing GitHub App configuration: ${missingEnv.join(", ")}.`,
            repoOwner: resolvedRepos.primary.owner,
            repoName: resolvedRepos.primary.name,
            repoFullName: resolvedRepos.primary.fullName,
            repos: resolvedRepos.repos,
            readOnly,
        };
    }

    const appId = parsePositiveInt(rawAppId);
    const installationId = parsePositiveInt(rawInstallationId);
    const privateKey = normalizePrivateKeyPem(rawPrivateKey ?? "");

    if (!appId || !installationId) {
        return {
            configured: false,
            missingEnv: [],
            error: "FORGES_GITHUB_APP_ID and FORGES_GITHUB_INSTALLATION_ID must be positive integers.",
            repoOwner: resolvedRepos.primary.owner,
            repoName: resolvedRepos.primary.name,
            repoFullName: resolvedRepos.primary.fullName,
            repos: resolvedRepos.repos,
            readOnly,
        };
    }

    if (!privateKey.includes("BEGIN") || !privateKey.includes("PRIVATE KEY")) {
        return {
            configured: false,
            missingEnv: [],
            error: "FORGES_GITHUB_PRIVATE_KEY must be a valid PEM private key.",
            repoOwner: resolvedRepos.primary.owner,
            repoName: resolvedRepos.primary.name,
            repoFullName: resolvedRepos.primary.fullName,
            repos: resolvedRepos.repos,
            readOnly,
        };
    }

    return {
        configured: true,
        missingEnv: [],
        repoOwner: resolvedRepos.primary.owner,
        repoName: resolvedRepos.primary.name,
        repoFullName: resolvedRepos.primary.fullName,
        repos: resolvedRepos.repos,
        appId,
        privateKey,
        installationId,
        readOnly,
    };
}

export function normalizeSourceControlState(raw: string | undefined): SourceControlThreadState {
    return (raw ?? "").trim().toLowerCase() === "closed" ? "closed" : "open";
}

export function buildSnapshotCacheKey(
    config: SourceControlConfig,
    state: SourceControlThreadState,
): string {
    const repoListKey = config.repos.map((r) => r.fullName.toLowerCase()).join(",");
    return `${repoListKey}:${state}:${config.readOnly ? "ro" : "rw"}`;
}

export function groupReposByOwner(repos: readonly RepoSlug[]): RepoSlug[][] {
    const byOwner = new Map<string, RepoSlug[]>();
    for (const repo of repos) {
        const key = repo.owner.toLowerCase();
        const bucket = byOwner.get(key) ?? [];
        bucket.push(repo);
        byOwner.set(key, bucket);
    }
    return Array.from(byOwner.values());
}

/**
 * Wraps fetch to guarantee a `User-Agent` header on every outbound request.
 * Cloudflare Workers' native fetch does not set a default User-Agent, and GitHub REST API
 * rejects requests without one with HTTP 403.
 */
export function createGitHubUserAgentFetch(baseFetch: FetchLike = fetch): FetchLike {
    return (input, init) => {
        const headers = new Headers(init?.headers);
        if (!headers.has("user-agent")) {
            headers.set("user-agent", SOURCE_CONTROL_USER_AGENT);
        }
        return baseFetch(input, {
            ...init,
            headers,
        });
    };
}
