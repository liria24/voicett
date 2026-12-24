import type { FetchLike as ForgeFetchLike } from "forges";
import {
    conditionalFetch,
    forgeErrorStatus,
    forgeMemoryCache,
    type ForgeProvider,
    forgeProvider,
    type ForgeResponseCache,
    githubAppCredentials,
    type GitHubProvider,
    type RepoRef,
} from "vite-hub/forge";
import {
    edgeCacheRequest,
    getEdgeCache,
    setBoundedMapEntry,
    writeEdgeJsonCache,
} from "../edge-cache";
import {
    createGitHubUserAgentFetch,
    type RepoSlug,
    SOURCE_CONTROL_CACHE_PREFIX,
    SOURCE_CONTROL_TIMEOUT_MS,
    SOURCE_CONTROL_USER_AGENT,
    type SourceControlConfig,
    SourceControlError,
} from "./config";

const INSTALLATION_ID_CACHE_TTL_MS = 6 * 60 * 60 * 1000;
const MAX_AUTH_CACHE_ENTRIES = 64;
const REST_CONDITIONAL_CACHE_MAX_SIZE = 2 * 1024 * 1024;
const REST_CONDITIONAL_CACHE_MAX_ENTRY_SIZE = 512 * 1024;

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

const installationIdCache = new Map<string, MemoryCacheEntry<number>>();
let restConditionalCache: ForgeResponseCache = createRestConditionalCache();

function createRestConditionalCache(): ForgeResponseCache {
    return forgeMemoryCache({
        maxSize: REST_CONDITIONAL_CACHE_MAX_SIZE,
        maxEntrySize: REST_CONDITIONAL_CACHE_MAX_ENTRY_SIZE,
    });
}

export function clearGitHubAuthCaches(): void {
    installationIdCache.clear();
    restConditionalCache = createRestConditionalCache();
}

function readStatusFromForgeError(err: unknown): number | undefined {
    const direct = forgeErrorStatus(err);
    if (direct !== undefined) {
        return direct;
    }
    if (err instanceof Error && "cause" in err) {
        return forgeErrorStatus((err as Error & { cause?: unknown }).cause);
    }
    return undefined;
}

function normalizeCustomFetch(fetchImpl?: ForgeFetchLike): ForgeFetchLike | undefined {
    if (!fetchImpl || fetchImpl === fetch) {
        return undefined;
    }
    return fetchImpl;
}

function toForgeFetch(fetchImpl?: ForgeFetchLike): typeof fetch | undefined {
    return normalizeCustomFetch(fetchImpl) as typeof fetch | undefined;
}

/**
 * Wraps authenticated GitHub REST GET calls with `User-Agent` injection plus ViteHub Forge's
 * `conditionalFetch()` (`If-None-Match` / `304 Not Modified`), keyed by stable App installation
 * identity so rotated installation tokens reuse cached ETags without burning primary rate limits.
 */
export function createConditionalGitHubRestFetch(
    appId: number,
    installationId: number,
    baseFetch?: ForgeFetchLike,
): ForgeFetchLike {
    const uaFetch = createGitHubUserAgentFetch(normalizeCustomFetch(baseFetch));
    return conditionalFetch(uaFetch as typeof fetch, {
        identity: `app:${appId}:${installationId}`,
        cache: restConditionalCache,
    }) as unknown as ForgeFetchLike;
}

/**
 * Resolves the GitHub App installation ID for a given repository owner.
 * Uses `FORGES_GITHUB_INSTALLATION_ID` directly for the primary owner and resolves other
 * owners (e.g. `liry24`) via `@vite-hub/forge` `githubAppCredentials().installation()` with
 * 6h public Memory + Edge Cache.
 */
export async function resolveInstallationIdForRepo(
    config: SourceControlConfig,
    repo: RepoSlug,
    options?: {
        fetchImpl?: ForgeFetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
        nowMs?: number;
        timeoutMs?: number;
        edgeCache?: Cache | null;
    },
): Promise<number> {
    if (!config.configured || !config.appId || !config.privateKey || !config.installationId) {
        throw new SourceControlError(
            503,
            "source_control_unconfigured",
            config.error ?? "GitHub App credentials are not configured.",
        );
    }

    if (repo.owner.toLowerCase() === config.repoOwner.toLowerCase()) {
        return config.installationId;
    }

    const nowMs = options?.nowMs ?? Date.now();
    const cacheKey = `${config.appId}:${repo.owner.toLowerCase()}`;
    const mem = installationIdCache.get(cacheKey);
    if (mem && mem.expiresAt > nowMs) {
        return mem.value;
    }

    const customFetch = normalizeCustomFetch(options?.fetchImpl);
    const edgeCache =
        options?.edgeCache !== undefined
            ? options.edgeCache
            : customFetch
              ? null
              : getEdgeCache();
    const edgeReq = edgeCacheRequest(SOURCE_CONTROL_CACHE_PREFIX, "install-id", cacheKey);
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeReq);
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as { id?: unknown; expiresAt?: unknown };
                if (
                    typeof parsed.id === "number" &&
                    parsed.id > 0 &&
                    typeof parsed.expiresAt === "number" &&
                    parsed.expiresAt > nowMs
                ) {
                    setBoundedMapEntry(
                        installationIdCache,
                        cacheKey,
                        { value: parsed.id, expiresAt: parsed.expiresAt },
                        MAX_AUTH_CACHE_ENTRIES,
                    );
                    return parsed.id;
                }
            }
        } catch {
            // Fall through to live lookup.
        }
    }

    const creds = githubAppCredentials({
        appId: config.appId,
        privateKey: config.privateKey,
        userAgent: SOURCE_CONTROL_USER_AGENT,
        fetch: toForgeFetch(options?.fetchImpl),
    });

    const timeoutMs = options?.timeoutMs ?? SOURCE_CONTROL_TIMEOUT_MS;
    let installationId: number;
    try {
        installationId = await creds.installation(repo.fullName, AbortSignal.timeout(timeoutMs));
    } catch (err) {
        const status = readStatusFromForgeError(err);
        if (status === 404) {
            throw new SourceControlError(
                404,
                "github_app_not_installed",
                `GitHub App is not installed on ${repo.fullName}. Install it on ${repo.owner} to enable access.`,
            );
        }
        throw new SourceControlError(
            status === 401 || status === 403 ? status : 502,
            "github_installation_lookup_failed",
            status !== undefined
                ? `GitHub installation lookup failed for ${repo.fullName} (HTTP ${status}).`
                : `GitHub installation lookup failed for ${repo.fullName}.`,
        );
    }

    const expiresAt = nowMs + INSTALLATION_ID_CACHE_TTL_MS;
    setBoundedMapEntry(
        installationIdCache,
        cacheKey,
        { value: installationId, expiresAt },
        MAX_AUTH_CACHE_ENTRIES,
    );

    writeEdgeJsonCache(
        edgeCache,
        edgeReq,
        { id: installationId, expiresAt },
        Math.floor(INSTALLATION_ID_CACHE_TTL_MS / 1000),
        options?.waitUntil,
    );

    return installationId;
}

/**
 * Exchanges & caches GitHub App Installation Access Tokens strictly in isolate memory via
 * `@vite-hub/forge`'s `githubAppCredentials().installationToken()` (Workers I/O-isolated,
 * never written to Cloudflare Edge Cache).
 */
export async function getCachedInstallationTokenForId(
    appId: number,
    privateKey: string,
    installationId: number,
    options?: {
        fetchImpl?: ForgeFetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
        timeoutMs?: number;
        refresh?: boolean;
    },
): Promise<string> {
    const creds = githubAppCredentials({
        appId,
        privateKey,
        userAgent: SOURCE_CONTROL_USER_AGENT,
        fetch: toForgeFetch(options?.fetchImpl),
    });
    const timeoutMs = options?.timeoutMs ?? SOURCE_CONTROL_TIMEOUT_MS;
    try {
        const minted = await creds.installationToken(installationId, {
            refresh: options?.refresh,
            signal: AbortSignal.timeout(timeoutMs),
        });
        return minted.token;
    } catch (err) {
        const status = readStatusFromForgeError(err);
        throw new SourceControlError(
            status === 401 || status === 403 ? status : 502,
            "github_token_exchange_failed",
            status !== undefined
                ? `GitHub installation token exchange failed (HTTP ${status}).`
                : "GitHub installation token exchange failed.",
        );
    }
}

export async function getCachedInstallationAuth(
    config: SourceControlConfig,
    options?: {
        fetchImpl?: ForgeFetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
        nowMs?: number;
        timeoutMs?: number;
        repo?: RepoSlug;
        refresh?: boolean;
    },
): Promise<{ installationId: number; token: string }> {
    if (!config.configured || !config.appId || !config.privateKey || !config.installationId) {
        throw new SourceControlError(
            503,
            "source_control_unconfigured",
            config.error ?? "GitHub App credentials are not configured.",
        );
    }
    const installationId = options?.repo
        ? await resolveInstallationIdForRepo(config, options.repo, options)
        : config.installationId;
    const token = await getCachedInstallationTokenForId(
        config.appId,
        config.privateKey,
        installationId,
        options,
    );
    return { installationId, token };
}

/**
 * Exchanges & caches GitHub App Installation Access Tokens for the target repository's installation.
 */
export async function getCachedInstallationToken(
    config: SourceControlConfig,
    options?: {
        fetchImpl?: ForgeFetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
        nowMs?: number;
        timeoutMs?: number;
        repo?: RepoSlug;
        refresh?: boolean;
    },
): Promise<string> {
    const auth = await getCachedInstallationAuth(config, options);
    return auth.token;
}

export async function createSourceControlProvider(
    config: SourceControlConfig,
    options?: {
        readOnly?: boolean;
        timeoutMs?: number;
        fetchImpl?: ForgeFetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
        repo?: RepoSlug;
    },
): Promise<GitHubProvider> {
    if (!config.configured || !config.appId || !config.privateKey || !config.installationId) {
        throw new SourceControlError(
            503,
            "source_control_unconfigured",
            config.error ?? "GitHub App credentials are not configured.",
        );
    }
    const { installationId, token } = await getCachedInstallationAuth(config, {
        fetchImpl: options?.fetchImpl,
        waitUntil: options?.waitUntil,
        timeoutMs: options?.timeoutMs,
        repo: options?.repo,
    });
    return forgeProvider({
        forge: "github",
        token,
        readOnly: options?.readOnly ?? config.readOnly,
        timeout: options?.timeoutMs ?? SOURCE_CONTROL_TIMEOUT_MS,
        userAgent: SOURCE_CONTROL_USER_AGENT,
        conditionalRequests: {
            identity: `app:${config.appId}:${installationId}`,
            cache: restConditionalCache,
        },
        fetch: toForgeFetch(options?.fetchImpl),
    });
}

export function makeRepoRef(provider: ForgeProvider, owner: string, name: string): RepoRef {
    return {
        forge: provider.forge,
        instance: provider.instance,
        owner,
        name,
    };
}
