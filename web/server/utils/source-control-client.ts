import type {
    Actor,
    ChecksSummary,
    CiRun,
    FetchLike as ForgeFetchLike,
    ForgeProvider,
    Page,
    RateLimit,
    RepoRef,
    SecurityAlert,
    Thread,
} from "forges";
import { github } from "forges/github";
import type {
    SecurityAlertKind,
    SecurityAlertSource,
    SecurityScannerStatus,
    SourceControlActor,
    SourceControlCheckState,
    SourceControlChecksSummary,
    SourceControlCiRunItem,
    SourceControlRateLimit,
    SourceControlRepoInfo,
    SourceControlRepoSummary,
    SourceControlSecurityAlert,
    SourceControlSnapshot,
    SourceControlThreadItem,
    SourceControlThreadState,
    SecuritySeverity,
} from "../../shared/types/source-control";
import { sortSecurityAlertsBySeverity } from "../../shared/utils/security-alerts";
import { type EnvRecord, isRecord, readEnvCsv, readEnvString } from "./env";
import {
    invalidateSwrCache,
    invalidateSwrMemoryCache,
    readSwrCache,
    resetSourceControlTierCacheForTest,
    scheduleSwrRevalidation,
    writeSwrCache,
} from "./source-control-cache";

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
const SOURCE_CONTROL_TIMEOUT_MS = 10_000;
const DEFAULT_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";
const GITHUB_JWT_LIFETIME_SECONDS = 480;
const GITHUB_TOKEN_REFRESH_MARGIN_MS = 60_000;
const INSTALLATION_ID_CACHE_TTL_MS = 6 * 60 * 60 * 1000;
const UNAVAILABLE_SCANNER_CACHE_TTL_MS = 6 * 60 * 60 * 1000;
const MAX_SC_CACHE_ENTRIES = 64;

const SECURITY_ALERT_KINDS = [
    "dependency",
    "code_scanning",
    "secret",
    "advisory",
] as const;

type GitHubAlertKind = (typeof SECURITY_ALERT_KINDS)[number];

const DEPENDENCY_BOT_LOGINS = new Set([
    "dependabot[bot]",
    "dependabot",
    "renovate[bot]",
    "renovate",
    "depfu[bot]",
    "snyk-bot",
]);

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

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

interface CommonRepoSlice {
    fetched_at: string;
    repo: SourceControlRepoInfo;
    repo_ok: boolean;
    ci_runs: SourceControlCiRunItem[];
    ci_ok: boolean;
    ci_rate_limit?: SourceControlRateLimit;
    security_alerts: SourceControlSecurityAlert[];
    security_sources: SecurityScannerStatus[];
    errors: string[];
}

interface CachedInstallationToken {
    token: string;
    expiresAtMs: number;
}

const commonMemoryCache = new Map<string, MemoryCacheEntry<CommonRepoSlice>>();
const installationIdCache = new Map<string, MemoryCacheEntry<number>>();
const installationTokenCache = new Map<string, CachedInstallationToken>();
const unavailableScannerCache = new Map<string, MemoryCacheEntry<true>>();
const rsaSigningKeyCache = new Map<string, CryptoKey>();

function setBoundedMap<V>(
    map: Map<string, V>,
    key: string,
    value: V,
    maxSize = MAX_SC_CACHE_ENTRIES,
): void {
    map.delete(key);
    map.set(key, value);
    while (map.size > maxSize) {
        const oldest = map.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        map.delete(oldest);
    }
}

interface WorkerCacheStorage {
    default?: Cache;
}

function getEdgeCache(): Cache | null {
    if (typeof caches === "undefined") {
        return null;
    }
    const storage = caches as unknown as WorkerCacheStorage;
    return storage.default ?? null;
}

function edgeCacheRequest(namespace: string, cacheKey: string): Request {
    return new Request(
        `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/source-control-v3/${namespace}/${encodeURIComponent(cacheKey)}`,
    );
}

function scheduleWork(
    work: Promise<unknown>,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    if (waitUntilFn) {
        waitUntilFn(work);
    } else {
        void work;
    }
}

export function resetSourceControlCacheForTest(): void {
    commonMemoryCache.clear();
    installationIdCache.clear();
    installationTokenCache.clear();
    unavailableScannerCache.clear();
    rsaSigningKeyCache.clear();
    resetSourceControlTierCacheForTest();
}

function setBoundedExpiringMap<T>(
    map: Map<string, MemoryCacheEntry<T>>,
    key: string,
    entry: MemoryCacheEntry<T>,
    nowMs: number,
    maxSize = MAX_SC_CACHE_ENTRIES,
): void {
    map.delete(key);
    map.set(key, entry);
    if (map.size <= maxSize) {
        return;
    }
    for (const [k, v] of map) {
        if (v.expiresAt <= nowMs) {
            map.delete(k);
        }
    }
    while (map.size > maxSize) {
        const oldest = map.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        map.delete(oldest);
    }
}

function commonRepoCacheKey(appId: number | undefined, repoFullName: string): string {
    return `${appId ?? "provider"}:${repoFullName.trim().toLowerCase()}`;
}

export async function invalidateSourceControlSnapshotCache(
    repoFullName?: string,
    options?: {
        env?: EnvRecord;
        config?: SourceControlConfig;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<void> {
    const edgeCache = getEdgeCache();
    const edgeDeletes: Array<Promise<unknown>> = [];

    if (!repoFullName) {
        commonMemoryCache.clear();
    } else {
        const normalized = repoFullName.trim().toLowerCase();
        const suffix = `:${normalized}`;
        for (const key of commonMemoryCache.keys()) {
            if (key === normalized || key.endsWith(suffix)) {
                commonMemoryCache.delete(key);
            }
        }
        if (edgeCache && options?.config?.appId) {
            const commonKey = commonRepoCacheKey(options.config.appId, repoFullName);
            edgeDeletes.push(
                edgeCache
                    .delete(edgeCacheRequest("repo-common", commonKey))
                    .catch(() => false),
            );
        }
    }

    const snapshotKeys = options?.config
        ? [
              buildSnapshotCacheKey(options.config, "open"),
              buildSnapshotCacheKey(options.config, "closed"),
          ]
        : undefined;

    if (options?.env || snapshotKeys) {
        await Promise.allSettled([
            invalidateSwrCache({
                namespace: "snapshot",
                keys: snapshotKeys,
                env: options?.env,
                useEdgeCache: true,
                waitUntil: options?.waitUntil,
            }),
            ...edgeDeletes,
        ]);
        return;
    }

    invalidateSwrMemoryCache("snapshot:");
    if (edgeDeletes.length > 0) {
        await Promise.allSettled(edgeDeletes);
    }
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
    return trimmed.replace(/\\r\\n/g, "\n").replace(/\\n/g, "\n").replace(/\r\n/g, "\n");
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

    const rawAppId = readEnvString(env, "FORGES_GITHUB_APP_ID");
    const rawPrivateKey = readEnvString(env, "FORGES_GITHUB_PRIVATE_KEY");
    const rawInstallationId = readEnvString(env, "FORGES_GITHUB_INSTALLATION_ID");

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

/**
 * Wraps fetch to guarantee a `User-Agent` header on every outbound request.
 * Cloudflare Workers' native fetch does not set a default User-Agent, and GitHub REST API
 * rejects requests without one with HTTP 403.
 */
export function createGitHubUserAgentFetch(baseFetch: ForgeFetchLike = fetch): ForgeFetchLike {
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

function toBase64UrlBytes(bytes: Uint8Array): string {
    let binary = "";
    for (const b of bytes) {
        binary += String.fromCharCode(b);
    }
    return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

function toBase64UrlString(text: string): string {
    return btoa(text).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/g, "");
}

function derLengthBytes(length: number): number[] {
    if (length < 128) {
        return [length];
    }
    const bytes: number[] = [];
    let remaining = length;
    while (remaining > 0) {
        bytes.unshift(remaining & 0xff);
        remaining >>= 8;
    }
    return [0x80 | bytes.length, ...bytes];
}

function wrapPkcs1InPkcs8(der: Uint8Array): Uint8Array<ArrayBuffer> {
    const algorithm = [
        0x30, 0x0d, 0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x01, 0x05, 0x00,
    ];
    const octetString = [0x04, ...derLengthBytes(der.length), ...der];
    const contents = [0x02, 0x01, 0x00, ...algorithm, ...octetString];
    const wrapped = [0x30, ...derLengthBytes(contents.length), ...contents];
    const out = new Uint8Array(new ArrayBuffer(wrapped.length));
    out.set(wrapped);
    return out;
}

async function importGitHubAppSigningKey(privateKeyPem: string): Promise<CryptoKey> {
    const cached = rsaSigningKeyCache.get(privateKeyPem);
    if (cached) {
        return cached;
    }
    const isPkcs1 = privateKeyPem.includes("BEGIN RSA PRIVATE KEY");
    const body = privateKeyPem.replace(/-----(?:BEGIN|END)[^-]+-----/g, "").replace(/\s+/g, "");
    const binary = atob(body);
    const der = new Uint8Array(new ArrayBuffer(binary.length));
    for (let i = 0; i < binary.length; i++) {
        der[i] = binary.charCodeAt(i);
    }
    const pkcs8: Uint8Array<ArrayBuffer> = isPkcs1 ? wrapPkcs1InPkcs8(der) : der;
    const key = await crypto.subtle.importKey(
        "pkcs8",
        pkcs8,
        { name: "RSASSA-PKCS1-v1_5", hash: "SHA-256" },
        false,
        ["sign"],
    );
    setBoundedMap(rsaSigningKeyCache, privateKeyPem, key, 4);
    return key;
}

export async function signGitHubAppJwt(
    appId: number,
    privateKeyPem: string,
    nowMs: number,
): Promise<string> {
    const key = await importGitHubAppSigningKey(privateKeyPem);
    const nowSec = Math.floor(nowMs / 1000);
    const header = toBase64UrlString(JSON.stringify({ alg: "RS256", typ: "JWT" }));
    const payload = toBase64UrlString(
        JSON.stringify({
            iss: String(appId),
            iat: nowSec - 60,
            exp: nowSec + GITHUB_JWT_LIFETIME_SECONDS,
        }),
    );
    const signingInput = `${header}.${payload}`;
    const sig = await crypto.subtle.sign(
        "RSASSA-PKCS1-v1_5",
        key,
        new TextEncoder().encode(signingInput),
    );
    return `${signingInput}.${toBase64UrlBytes(new Uint8Array(sig))}`;
}

async function fetchJsonWithTimeout(
    fetchImpl: ForgeFetchLike,
    url: string,
    init: RequestInit,
    timeoutMs: number,
): Promise<{ ok: boolean; status: number; headers: Headers; data: unknown }> {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    try {
        const res = await fetchImpl(url, { ...init, signal: controller.signal });
        if (!res.ok) {
            await res.body?.cancel().catch(() => undefined);
            return { ok: false, status: res.status, headers: res.headers, data: null };
        }
        const data: unknown = await res.json();
        return { ok: true, status: res.status, headers: res.headers, data };
    } finally {
        clearTimeout(timer);
    }
}

/**
 * Resolves the GitHub App installation ID for a given repository owner.
 * Uses `FORGES_GITHUB_INSTALLATION_ID` directly for the primary owner and resolves other
 * owners (e.g. `liry24`) via `GET /repos/{owner}/{repo}/installation` with 6h caching.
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

    const edgeCache =
        options?.edgeCache !== undefined
            ? options.edgeCache
            : options?.fetchImpl
              ? null
              : getEdgeCache();
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeCacheRequest("install-id", cacheKey));
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as { id?: unknown; expiresAt?: unknown };
                if (
                    typeof parsed.id === "number" &&
                    parsed.id > 0 &&
                    typeof parsed.expiresAt === "number" &&
                    parsed.expiresAt > nowMs
                ) {
                    setBoundedMap(installationIdCache, cacheKey, {
                        value: parsed.id,
                        expiresAt: parsed.expiresAt,
                    });
                    return parsed.id;
                }
            }
        } catch {
            // Fall through to live lookup.
        }
    }

    const jwt = await signGitHubAppJwt(config.appId, config.privateKey, nowMs);
    const fetchImpl = createGitHubUserAgentFetch(options?.fetchImpl);
    const res = await fetchJsonWithTimeout(
        fetchImpl,
        `https://api.github.com/repos/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}/installation`,
        {
            method: "GET",
            headers: {
                Accept: "application/vnd.github+json",
                Authorization: `Bearer ${jwt}`,
                "X-GitHub-Api-Version": "2022-11-28",
            },
        },
        options?.timeoutMs ?? SOURCE_CONTROL_TIMEOUT_MS,
    );

    if (res.status === 404) {
        throw new SourceControlError(
            404,
            "github_app_not_installed",
            `GitHub App is not installed on ${repo.fullName}. Install it on ${repo.owner} to enable access.`,
        );
    }
    if (!res.ok) {
        throw new SourceControlError(
            res.status === 401 || res.status === 403 ? res.status : 502,
            "github_installation_lookup_failed",
            `GitHub installation lookup failed for ${repo.fullName} (HTTP ${res.status}).`,
        );
    }

    const payload = res.data;
    if (!isRecord(payload) || typeof payload.id !== "number" || payload.id <= 0) {
        throw new SourceControlError(
            502,
            "github_installation_lookup_invalid",
            `GitHub installation lookup returned invalid payload for ${repo.fullName}.`,
        );
    }

    const expiresAt = nowMs + INSTALLATION_ID_CACHE_TTL_MS;
    setBoundedMap(installationIdCache, cacheKey, { value: payload.id, expiresAt });

    if (edgeCache) {
        const ttlSec = Math.floor(INSTALLATION_ID_CACHE_TTL_MS / 1000);
        scheduleWork(
            edgeCache
                .put(
                    edgeCacheRequest("install-id", cacheKey),
                    new Response(JSON.stringify({ id: payload.id, expiresAt }), {
                        headers: {
                            "Content-Type": "application/json",
                            "Cache-Control": `public, max-age=${ttlSec}`,
                        },
                    }),
                )
                .catch(() => undefined),
            options?.waitUntil,
        );
    }

    return payload.id;
}

export async function getCachedInstallationTokenForId(
    appId: number,
    privateKey: string,
    installationId: number,
    options?: {
        fetchImpl?: ForgeFetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
        nowMs?: number;
        timeoutMs?: number;
    },
): Promise<string> {
    const nowMs = options?.nowMs ?? Date.now();
    const tokenKey = `${appId}:${installationId}`;
    const mem = installationTokenCache.get(tokenKey);
    if (mem && mem.expiresAtMs - GITHUB_TOKEN_REFRESH_MARGIN_MS > nowMs) {
        return mem.token;
    }

    // Installation Bearer tokens are sensitive credentials: keep strictly in isolate memory
    // and never read from or write to shared Cloudflare Edge Cache.
    const jwt = await signGitHubAppJwt(appId, privateKey, nowMs);
    const fetchImpl = createGitHubUserAgentFetch(options?.fetchImpl);
    const res = await fetchJsonWithTimeout(
        fetchImpl,
        `https://api.github.com/app/installations/${installationId}/access_tokens`,
        {
            method: "POST",
            headers: {
                Accept: "application/vnd.github+json",
                Authorization: `Bearer ${jwt}`,
                "X-GitHub-Api-Version": "2022-11-28",
            },
        },
        options?.timeoutMs ?? SOURCE_CONTROL_TIMEOUT_MS,
    );

    if (!res.ok) {
        throw new SourceControlError(
            res.status === 401 || res.status === 403 ? res.status : 502,
            "github_token_exchange_failed",
            `GitHub installation token exchange failed (HTTP ${res.status}).`,
        );
    }

    const payload = res.data;
    if (!isRecord(payload) || typeof payload.token !== "string" || payload.token.length === 0) {
        throw new SourceControlError(
            502,
            "github_token_exchange_invalid",
            "GitHub installation token response did not include a token.",
        );
    }

    const parsedExpiry =
        typeof payload.expires_at === "string" ? Date.parse(payload.expires_at) : Number.NaN;
    const expiresAtMs = Number.isFinite(parsedExpiry) ? parsedExpiry : nowMs + 55 * 60 * 1000;
    const entry: CachedInstallationToken = {
        token: payload.token,
        expiresAtMs,
    };
    setBoundedMap(installationTokenCache, tokenKey, entry, 16);

    return entry.token;
}

/**
 * Exchanges & caches GitHub App Installation Access Tokens for the primary installation.
 */
export async function getCachedInstallationToken(
    config: SourceControlConfig,
    options?: {
        fetchImpl?: ForgeFetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
        nowMs?: number;
        timeoutMs?: number;
        repo?: RepoSlug;
    },
): Promise<string> {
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
    return getCachedInstallationTokenForId(config.appId, config.privateKey, installationId, options);
}

export function createSourceControlProvider(
    config: SourceControlConfig,
    options?: {
        readOnly?: boolean;
        timeoutMs?: number;
        fetchImpl?: ForgeFetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
        repo?: RepoSlug;
    },
): ForgeProvider {
    if (!config.configured || !config.appId || !config.privateKey || !config.installationId) {
        throw new SourceControlError(
            503,
            "source_control_unconfigured",
            config.error ?? "GitHub App credentials are not configured.",
        );
    }
    return github({
        auth: {
            type: "token",
            token: () =>
                getCachedInstallationToken(config, {
                    fetchImpl: options?.fetchImpl,
                    waitUntil: options?.waitUntil,
                    timeoutMs: options?.timeoutMs,
                    repo: options?.repo,
                }),
        },
        readOnly: options?.readOnly ?? config.readOnly,
        timeout: options?.timeoutMs ?? SOURCE_CONTROL_TIMEOUT_MS,
        fetch: createGitHubUserAgentFetch(options?.fetchImpl),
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

export function normalizeSourceControlState(raw: string | undefined): SourceControlThreadState {
    return (raw ?? "").trim().toLowerCase() === "closed" ? "closed" : "open";
}

function toIsoString(date: Date | undefined): string | undefined {
    if (!date) {
        return undefined;
    }
    const ms = date.getTime();
    return Number.isFinite(ms) ? date.toISOString() : undefined;
}

function mapActor(actor: Actor | undefined): SourceControlActor | undefined {
    if (!actor) {
        return undefined;
    }
    return {
        login: actor.login,
        name: actor.name,
        avatar_url: actor.avatarUrl,
        url: actor.url,
    };
}

function mapChecks(checks: ChecksSummary | undefined): SourceControlChecksSummary | undefined {
    if (!checks) {
        return undefined;
    }
    return {
        state: checks.state,
        total: checks.total,
        failed: checks.failed,
        url: checks.url,
    };
}

function isDependencyPrFields(params: {
    kind: "pull_request" | "issue";
    authorLogin?: string;
    authorIsBot?: boolean;
    labels: readonly { name: string }[];
    title: string;
}): boolean {
    if (params.kind !== "pull_request") {
        return false;
    }
    const login = (params.authorLogin ?? "").toLowerCase();
    if (DEPENDENCY_BOT_LOGINS.has(login)) {
        return true;
    }
    if (params.labels.some((label) => label.name.trim().toLowerCase() === "dependencies")) {
        return true;
    }
    if (
        (params.authorIsBot === true || login.endsWith("[bot]")) &&
        /^(?:build|chore)\(deps/i.test(params.title)
    ) {
        return true;
    }
    return false;
}

export function isDependencyPullRequest(thread: Thread): boolean {
    return isDependencyPrFields({
        kind: thread.kind === "pull_request" ? "pull_request" : "issue",
        authorLogin: thread.author?.login,
        authorIsBot: thread.author?.isBotHint,
        labels: thread.labels,
        title: thread.title,
    });
}

function mapThread(thread: Thread, repoFullName: string): SourceControlThreadItem {
    const parsedNum = Number.parseInt(thread.ref.number, 10);
    return {
        repo: repoFullName,
        kind: thread.kind === "pull_request" ? "pull_request" : "issue",
        number: Number.isFinite(parsedNum) ? parsedNum : 0,
        title: thread.title,
        state: thread.state,
        is_draft: thread.isDraft,
        author: mapActor(thread.author),
        labels: thread.labels.map((label) => ({
            name: label.name,
            color: label.colour,
        })),
        reviewers: thread.reviewers.map((reviewer) => ({
            login: reviewer.actor.login,
            state: reviewer.state,
        })),
        checks: mapChecks(thread.checks),
        head_branch: thread.branches?.head.ref,
        base_branch: thread.branches?.base.ref,
        comment_count: thread.commentCount,
        is_dependency_pr: isDependencyPullRequest(thread),
        url: thread.url,
        created_at: toIsoString(thread.createdAt),
        updated_at: toIsoString(thread.updatedAt),
        merged_at: toIsoString(thread.mergedAt),
    };
}

function mapCiRun(run: CiRun, repoFullName: string): SourceControlCiRunItem {
    const startedMs = run.startedAt?.getTime() ?? run.createdAt?.getTime();
    const completedMs = run.completedAt?.getTime();
    const durationSeconds =
        startedMs !== undefined && completedMs !== undefined && completedMs >= startedMs
            ? Math.round((completedMs - startedMs) / 1000)
            : undefined;
    return {
        repo: repoFullName,
        id: `${repoFullName}:${run.ref.id}`,
        name: run.name,
        branch: run.branch,
        sha: run.sha,
        state: run.state,
        event: run.eventRaw,
        actor: mapActor(run.actor),
        url: run.url,
        started_at: toIsoString(run.startedAt ?? run.createdAt),
        completed_at: toIsoString(run.completedAt),
        duration_seconds: durationSeconds,
    };
}

function mapAlertKindToSource(kind: SecurityAlertKind): SecurityAlertSource {
    switch (kind) {
        case "dependency":
            return "github_dependabot";
        case "code_scanning":
            return "github_code_scanning";
        case "secret":
            return "github_secret_scanning";
        case "advisory":
            return "github_advisory";
        default:
            return "github_advisory";
    }
}

const ADVISORY_ID_PATTERN =
    /\b(?:GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}|CVE-\d{4}-\d{4,}|GO-\d{4}-\d{4,}|RUSTSEC-\d{4}-\d{4})\b/gi;

function collectAdvisoryIdsFromString(input: string | undefined, target: Set<string>): void {
    if (!input) {
        return;
    }
    const matches = input.match(ADVISORY_ID_PATTERN);
    if (!matches) {
        return;
    }
    for (const match of matches) {
        target.add(match.toUpperCase());
    }
}

export function extractAdvisoryIds(alert: SecurityAlert): string[] {
    const ids = new Set<string>();
    collectAdvisoryIdsFromString(alert.title, ids);
    collectAdvisoryIdsFromString(alert.url, ids);
    if (isRecord(alert.raw)) {
        if (typeof alert.raw.ghsa_id === "string") {
            collectAdvisoryIdsFromString(alert.raw.ghsa_id, ids);
        }
        if (typeof alert.raw.cve_id === "string") {
            collectAdvisoryIdsFromString(alert.raw.cve_id, ids);
        }
        if (isRecord(alert.raw.security_advisory)) {
            const adv = alert.raw.security_advisory;
            if (typeof adv.ghsa_id === "string") {
                collectAdvisoryIdsFromString(adv.ghsa_id, ids);
            }
            if (typeof adv.cve_id === "string") {
                collectAdvisoryIdsFromString(adv.cve_id, ids);
            }
        }
    }
    return Array.from(ids);
}

function mapSecurityAlert(alert: SecurityAlert, repoFullName: string): SourceControlSecurityAlert {
    const source = mapAlertKindToSource(alert.kind);
    return {
        repo: repoFullName,
        id: `${repoFullName}:${source}:${alert.ref.id}`,
        advisory_ids: extractAdvisoryIds(alert),
        source,
        kind: alert.kind,
        severity: alert.severity,
        state: alert.state,
        title: alert.title,
        package_name: alert.package?.name,
        ecosystem: alert.package?.ecosystem,
        installed_version: alert.package?.vulnerableRange,
        fixed_version: alert.package?.fixedIn,
        url: alert.url,
        created_at: toIsoString(alert.createdAt),
    };
}

function mapRateLimit(rl: RateLimit | undefined): SourceControlRateLimit | undefined {
    if (!rl || typeof rl.remaining !== "number" || typeof rl.limit !== "number") {
        return undefined;
    }
    return {
        remaining: rl.remaining,
        limit: rl.limit,
        reset_at: toIsoString(rl.resetAt),
    };
}

function normalizeSeverity(raw: unknown): SecuritySeverity {
    if (typeof raw !== "string") {
        return "unknown";
    }
    switch (raw.trim().toLowerCase()) {
        case "critical":
            return "critical";
        case "high":
            return "high";
        case "moderate":
        case "medium":
            return "medium";
        case "low":
            return "low";
        default:
            return "unknown";
    }
}

function mapRollupState(raw: unknown): "pending" | "success" | "failure" | "unknown" {
    if (typeof raw !== "string") {
        return "unknown";
    }
    switch (raw.toUpperCase()) {
        case "SUCCESS":
            return "success";
        case "FAILURE":
        case "ERROR":
            return "failure";
        case "PENDING":
        case "EXPECTED":
            return "pending";
        default:
            return "unknown";
    }
}

function mapWorkflowRunState(status: unknown, conclusion: unknown): SourceControlCheckState {
    const st = typeof status === "string" ? status.toLowerCase() : "";
    if (st === "queued" || st === "in_progress" || st === "waiting" || st === "requested") {
        return "pending";
    }
    const concl = typeof conclusion === "string" ? conclusion.toLowerCase() : "";
    switch (concl) {
        case "success":
            return "success";
        case "failure":
        case "timed_out":
        case "startup_failure":
        case "action_required":
            return "failure";
        case "cancelled":
        case "skipped":
        case "neutral":
        case "stale":
            return "neutral";
        default:
            return st === "completed" ? "neutral" : "unknown";
    }
}

function getErrorName(err: unknown): string {
    return err instanceof Error ? err.name : "";
}

function getErrorStatus(err: unknown): number | undefined {
    if (isRecord(err) && typeof err.status === "number") {
        return err.status;
    }
    return undefined;
}

function isUnavailableAlertError(err: unknown): boolean {
    const name = getErrorName(err);
    const status = getErrorStatus(err);
    return (
        name === "ForbiddenError" ||
        name === "InsufficientScopeError" ||
        name === "NotFoundError" ||
        name === "UnsupportedOperationError" ||
        status === 403 ||
        status === 404
    );
}

function pickLatestRateLimit(
    pages: ReadonlyArray<Page<unknown> | null>,
): SourceControlRateLimit | undefined {
    for (const page of pages) {
        const mapped = mapRateLimit(page?.rateLimit);
        if (mapped) {
            return mapped;
        }
    }
    return undefined;
}

function sortThreadsDesc(items: SourceControlThreadItem[]): SourceControlThreadItem[] {
    return items.sort((a, b) => {
        const aMs = Date.parse(a.updated_at ?? a.created_at ?? "") || 0;
        const bMs = Date.parse(b.updated_at ?? b.created_at ?? "") || 0;
        return bMs - aMs;
    });
}

function sortCiRunsDesc(items: SourceControlCiRunItem[]): SourceControlCiRunItem[] {
    return items.sort((a, b) => {
        const aMs = Date.parse(a.started_at ?? a.completed_at ?? "") || 0;
        const bMs = Date.parse(b.started_at ?? b.completed_at ?? "") || 0;
        return bMs - aMs;
    });
}

export function aggregateScannerStatuses(
    perRepoStatuses: readonly SecurityScannerStatus[],
): SecurityScannerStatus[] {
    const bySource = new Map<SecurityAlertSource, SecurityScannerStatus>();
    for (const st of perRepoStatuses) {
        const existing = bySource.get(st.source);
        if (!existing) {
            bySource.set(st.source, { ...st });
            continue;
        }
        existing.count += st.count;
        if (st.status === "error") {
            existing.status = "error";
            existing.detail = st.detail ?? existing.detail;
        } else if (st.status === "ok" && existing.status !== "error") {
            existing.status = "ok";
            existing.detail = undefined;
        }
    }
    return Array.from(bySource.values());
}

async function isScannerCachedUnavailable(
    repoFullName: string,
    kind: "code_scanning" | "secret",
    edgeCache: Cache | null,
    nowMs: number,
): Promise<boolean> {
    const key = `${repoFullName}:${kind}`;
    const mem = unavailableScannerCache.get(key);
    if (mem && mem.expiresAt > nowMs) {
        return true;
    }
    if (edgeCache) {
        try {
            const res = await edgeCache.match(edgeCacheRequest("scanner-unavail", key));
            if (res) {
                const parsed = (await res.json()) as { expiresAt?: unknown };
                if (typeof parsed.expiresAt === "number" && parsed.expiresAt > nowMs) {
                    setBoundedMap(unavailableScannerCache, key, {
                        value: true,
                        expiresAt: parsed.expiresAt,
                    });
                    return true;
                }
            }
        } catch {
            // Fall through to live check.
        }
    }
    return false;
}

function markScannerUnavailable(
    repoFullName: string,
    kind: "code_scanning" | "secret",
    edgeCache: Cache | null,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    const key = `${repoFullName}:${kind}`;
    const expiresAt = nowMs + UNAVAILABLE_SCANNER_CACHE_TTL_MS;
    setBoundedMap(unavailableScannerCache, key, { value: true, expiresAt });
    if (edgeCache) {
        const ttlSec = Math.floor(UNAVAILABLE_SCANNER_CACHE_TTL_MS / 1000);
        scheduleWork(
            edgeCache
                .put(
                    edgeCacheRequest("scanner-unavail", key),
                    new Response(JSON.stringify({ expiresAt }), {
                        headers: {
                            "Content-Type": "application/json",
                            "Cache-Control": `public, max-age=${ttlSec}`,
                        },
                    }),
                )
                .catch(() => undefined),
            waitUntilFn,
        );
    }
}

async function readCommonRepoCache(
    cacheKey: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<CommonRepoSlice | null> {
    const hit = commonMemoryCache.get(cacheKey);
    if (hit) {
        if (hit.expiresAt > nowMs) {
            commonMemoryCache.delete(cacheKey);
            commonMemoryCache.set(cacheKey, hit);
            return hit.value;
        }
        commonMemoryCache.delete(cacheKey);
    }
    if (edgeCache) {
        try {
            const res = await edgeCache.match(edgeCacheRequest("repo-common", cacheKey));
            if (res) {
                const raw: unknown = await res.json();
                if (
                    isRecord(raw) &&
                    "value" in raw &&
                    isRecord(raw.value) &&
                    typeof raw.expiresAt === "number" &&
                    raw.expiresAt > nowMs
                ) {
                    const slice = raw.value as unknown as CommonRepoSlice;
                    setBoundedExpiringMap(
                        commonMemoryCache,
                        cacheKey,
                        { value: slice, expiresAt: raw.expiresAt },
                        nowMs,
                    );
                    return slice;
                }
            }
        } catch {
            // Fall through to live fetch on edge cache errors.
        }
    }
    return null;
}

function writeCommonRepoCache(
    cacheKey: string,
    slice: CommonRepoSlice,
    ttlMs: number,
    edgeCache: Cache | null,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    const expiresAt = nowMs + ttlMs;
    setBoundedExpiringMap(commonMemoryCache, cacheKey, { value: slice, expiresAt }, nowMs);
    if (edgeCache) {
        const ttlSec = Math.max(1, Math.floor(ttlMs / 1000));
        scheduleWork(
            edgeCache
                .put(
                    edgeCacheRequest("repo-common", cacheKey),
                    new Response(JSON.stringify({ value: slice, expiresAt }), {
                        headers: {
                            "Content-Type": "application/json",
                            "Cache-Control": `public, max-age=${ttlSec}`,
                        },
                    }),
                )
                .catch(() => undefined),
            waitUntilFn,
        );
    }
}

interface GraphQLBatchResult {
    repos: Map<
        string,
        {
            info: SourceControlRepoInfo;
            pullRequests: SourceControlThreadItem[];
            issues: SourceControlThreadItem[];
            dependabotAlerts: SourceControlSecurityAlert[];
            dependabotStatus: SecurityScannerStatus;
            error?: string;
        }
    >;
    rateLimit?: SourceControlRateLimit;
    fatalError?: string;
}

function escapeGraphqlString(value: string): string {
    return value.replace(/\\/g, "\\\\").replace(/"/g, '\\"');
}

function buildOwnerGraphQLQuery(
    repos: readonly RepoSlug[],
    state: SourceControlThreadState,
    includeDependabot: boolean,
): string {
    const prStates = state === "closed" ? "[CLOSED, MERGED]" : "[OPEN]";
    const issueStates = state === "closed" ? "[CLOSED]" : "[OPEN]";
    const vulnBlock = includeDependabot
        ? `
    vulnerabilityAlerts(first: 30, states: [OPEN]) {
      nodes {
        id
        number
        createdAt
        securityVulnerability {
          severity
          vulnerableVersionRange
          firstPatchedVersion { identifier }
          package { name ecosystem }
          advisory {
            ghsaId
            summary
            permalink
            identifiers { type value }
          }
        }
      }
    }`
        : "";

    const repoBlocks = repos
        .map(
            (repo, idx) => `
  r${idx}: repository(owner: "${escapeGraphqlString(repo.owner)}", name: "${escapeGraphqlString(repo.name)}") {
    nameWithOwner
    url
    visibility
    defaultBranchRef { name }
    openIssues: issues(states: [OPEN]) { totalCount }
    pullRequests(first: 25, states: ${prStates}, orderBy: { field: UPDATED_AT, direction: DESC }) {
      nodes {
        number
        title
        state
        isDraft
        url
        createdAt
        updatedAt
        mergedAt
        headRefName
        baseRefName
        author { login avatarUrl url }
        comments { totalCount }
        labels(first: 8) { nodes { name color } }
        reviews(last: 6) { nodes { state author { login } } }
        commits(last: 1) {
          nodes {
            commit {
              statusCheckRollup {
                state
                contexts(first: 1) { totalCount }
              }
            }
          }
        }
      }
    }
    issues(first: 25, states: ${issueStates}, orderBy: { field: UPDATED_AT, direction: DESC }) {
      nodes {
        number
        title
        state
        url
        createdAt
        updatedAt
        author { login avatarUrl url }
        comments { totalCount }
        labels(first: 8) { nodes { name color } }
      }
    }${vulnBlock}
  }`,
        )
        .join("\n");

    return `query SourceControlBatch {
  rateLimit { remaining limit resetAt }${repoBlocks}
}`;
}

function parseGraphqlActor(raw: unknown): SourceControlActor | undefined {
    if (!isRecord(raw) || typeof raw.login !== "string") {
        return undefined;
    }
    return {
        login: raw.login,
        avatar_url: typeof raw.avatarUrl === "string" ? raw.avatarUrl : undefined,
        url: typeof raw.url === "string" ? raw.url : undefined,
    };
}

function parseGraphqlLabels(raw: unknown): Array<{ name: string; color?: string }> {
    if (!isRecord(raw) || !Array.isArray(raw.nodes)) {
        return [];
    }
    const out: Array<{ name: string; color?: string }> = [];
    for (const item of raw.nodes) {
        if (isRecord(item) && typeof item.name === "string") {
            out.push({
                name: item.name,
                color: typeof item.color === "string" ? item.color : undefined,
            });
        }
    }
    return out;
}

function parseGraphqlPr(raw: unknown, repoFullName: string): SourceControlThreadItem | null {
    if (!isRecord(raw) || typeof raw.number !== "number" || typeof raw.title !== "string") {
        return null;
    }
    const author = parseGraphqlActor(raw.author);
    const labels = parseGraphqlLabels(raw.labels);
    const stateRaw = typeof raw.state === "string" ? raw.state.toLowerCase() : "open";
    const state = stateRaw === "merged" ? "merged" : stateRaw === "closed" ? "closed" : "open";

    const latestByReviewer = new Map<string, { login: string; state: string }>();
    if (isRecord(raw.reviews) && Array.isArray(raw.reviews.nodes)) {
        for (const rev of raw.reviews.nodes) {
            if (!isRecord(rev) || !isRecord(rev.author) || typeof rev.author.login !== "string") {
                continue;
            }
            const reviewerKey = rev.author.login.toLowerCase();
            latestByReviewer.delete(reviewerKey);
            latestByReviewer.set(reviewerKey, {
                login: rev.author.login,
                state: typeof rev.state === "string" ? rev.state.toLowerCase() : "commented",
            });
        }
    }
    const reviewers = Array.from(latestByReviewer.values());

    let checks: SourceControlChecksSummary | undefined;
    if (isRecord(raw.commits) && Array.isArray(raw.commits.nodes)) {
        const lastCommitNode = raw.commits.nodes[0];
        if (isRecord(lastCommitNode) && isRecord(lastCommitNode.commit)) {
            const rollup = lastCommitNode.commit.statusCheckRollup;
            if (isRecord(rollup)) {
                const total =
                    isRecord(rollup.contexts) && typeof rollup.contexts.totalCount === "number"
                        ? rollup.contexts.totalCount
                        : undefined;
                checks = {
                    state: mapRollupState(rollup.state),
                    total,
                };
            }
        }
    }

    const commentCount =
        isRecord(raw.comments) && typeof raw.comments.totalCount === "number"
            ? raw.comments.totalCount
            : undefined;

    return {
        repo: repoFullName,
        kind: "pull_request",
        number: raw.number,
        title: raw.title,
        state,
        is_draft: raw.isDraft === true,
        author,
        labels,
        reviewers,
        checks,
        head_branch: typeof raw.headRefName === "string" ? raw.headRefName : undefined,
        base_branch: typeof raw.baseRefName === "string" ? raw.baseRefName : undefined,
        comment_count: commentCount,
        is_dependency_pr: isDependencyPrFields({
            kind: "pull_request",
            authorLogin: author?.login,
            labels,
            title: raw.title,
        }),
        url: typeof raw.url === "string" ? raw.url : undefined,
        created_at: typeof raw.createdAt === "string" ? raw.createdAt : undefined,
        updated_at: typeof raw.updatedAt === "string" ? raw.updatedAt : undefined,
        merged_at: typeof raw.mergedAt === "string" ? raw.mergedAt : undefined,
    };
}

function parseGraphqlIssue(raw: unknown, repoFullName: string): SourceControlThreadItem | null {
    if (!isRecord(raw) || typeof raw.number !== "number" || typeof raw.title !== "string") {
        return null;
    }
    const author = parseGraphqlActor(raw.author);
    const labels = parseGraphqlLabels(raw.labels);
    const stateRaw = typeof raw.state === "string" ? raw.state.toLowerCase() : "open";
    const commentCount =
        isRecord(raw.comments) && typeof raw.comments.totalCount === "number"
            ? raw.comments.totalCount
            : undefined;

    return {
        repo: repoFullName,
        kind: "issue",
        number: raw.number,
        title: raw.title,
        state: stateRaw === "closed" ? "closed" : "open",
        is_draft: false,
        author,
        labels,
        reviewers: [],
        comment_count: commentCount,
        is_dependency_pr: false,
        url: typeof raw.url === "string" ? raw.url : undefined,
        created_at: typeof raw.createdAt === "string" ? raw.createdAt : undefined,
        updated_at: typeof raw.updatedAt === "string" ? raw.updatedAt : undefined,
    };
}

function parseGraphqlVulnerabilityAlert(
    raw: unknown,
    repoFullName: string,
): SourceControlSecurityAlert | null {
    if (!isRecord(raw)) {
        return null;
    }
    const vuln = isRecord(raw.securityVulnerability) ? raw.securityVulnerability : null;
    if (!vuln) {
        return null;
    }
    const pkg = isRecord(vuln.package) ? vuln.package : null;
    const adv = isRecord(vuln.advisory) ? vuln.advisory : null;

    const advisoryIds = new Set<string>();
    if (adv && typeof adv.ghsaId === "string") {
        advisoryIds.add(adv.ghsaId.toUpperCase());
    }
    if (adv && Array.isArray(adv.identifiers)) {
        for (const ident of adv.identifiers) {
            if (isRecord(ident) && typeof ident.value === "string") {
                advisoryIds.add(ident.value.toUpperCase());
            }
        }
    }

    const alertNum = typeof raw.number === "number" ? String(raw.number) : String(raw.id ?? "");
    const pkgName = pkg && typeof pkg.name === "string" ? pkg.name : undefined;
    const ecosystem = pkg && typeof pkg.ecosystem === "string" ? pkg.ecosystem.toLowerCase() : undefined;
    const title =
        adv && typeof adv.summary === "string" && adv.summary.trim().length > 0
            ? adv.summary.trim()
            : pkgName
              ? `Vulnerability in ${pkgName}`
              : "Dependabot security alert";
    const fixedVersion =
        isRecord(vuln.firstPatchedVersion) && typeof vuln.firstPatchedVersion.identifier === "string"
            ? vuln.firstPatchedVersion.identifier
            : undefined;
    const url =
        typeof raw.number === "number"
            ? `https://github.com/${repoFullName}/security/dependabot/${raw.number}`
            : adv && typeof adv.permalink === "string"
              ? adv.permalink
              : undefined;

    return {
        repo: repoFullName,
        id: `${repoFullName}:github_dependabot:${alertNum}`,
        advisory_ids: Array.from(advisoryIds),
        source: "github_dependabot",
        kind: "dependency",
        severity: normalizeSeverity(vuln.severity),
        state: "open",
        title,
        package_name: pkgName,
        ecosystem,
        installed_version:
            typeof vuln.vulnerableVersionRange === "string"
                ? vuln.vulnerableVersionRange
                : undefined,
        fixed_version: fixedVersion,
        url,
        created_at: typeof raw.createdAt === "string" ? raw.createdAt : undefined,
    };
}

function isGraphqlPermissionOrUnavailableError(errItem: Record<string, unknown>): boolean {
    if (typeof errItem.type === "string") {
        const errType = errItem.type.trim().toUpperCase();
        if (errType === "FORBIDDEN" || errType === "INSUFFICIENT_SCOPES" || errType === "NOT_FOUND") {
            return true;
        }
        return false;
    }
    const msg = typeof errItem.message === "string" ? errItem.message : "";
    if (/\b(?:rate limit|secondary rate|timeout|something went wrong|internal)\b/i.test(msg)) {
        return false;
    }
    return /\b(?:forbidden|permission|not enabled|disabled|resource not accessible|insufficient)\b/i.test(
        msg,
    );
}

async function fetchOwnerReposViaGraphQL(
    repos: readonly RepoSlug[],
    state: SourceControlThreadState,
    includeDependabot: boolean,
    token: string,
    fetchImpl: ForgeFetchLike,
): Promise<GraphQLBatchResult> {
    const query = buildOwnerGraphQLQuery(repos, state, includeDependabot);
    const out: GraphQLBatchResult = { repos: new Map() };

    let res: { ok: boolean; status: number; headers: Headers; data: unknown };
    try {
        res = await fetchJsonWithTimeout(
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
            SOURCE_CONTROL_TIMEOUT_MS,
        );
    } catch (err) {
        console.warn("[source-control] GitHub GraphQL request failed", err);
        out.fatalError = "GitHub GraphQL request failed";
        return out;
    }

    if (!res.ok) {
        console.warn("[source-control] GitHub GraphQL HTTP error", res.status);
        out.fatalError = `GitHub GraphQL HTTP ${res.status}`;
        return out;
    }

    const body = res.data;
    if (!isRecord(body)) {
        out.fatalError = "GitHub GraphQL returned invalid response";
        return out;
    }

    const errorsByAlias = new Map<
        string,
        { repoErr?: string; vulnForbidden?: boolean; vulnError?: boolean }
    >();
    if (Array.isArray(body.errors) && body.errors.length > 0) {
        console.warn("[source-control] GitHub GraphQL partial errors", body.errors);
        for (const errItem of body.errors) {
            if (!isRecord(errItem)) {
                continue;
            }
            const path = Array.isArray(errItem.path) ? errItem.path : [];
            const alias = typeof path[0] === "string" ? path[0] : "";
            if (!alias) {
                if (!out.fatalError) {
                    out.fatalError = "GitHub GraphQL returned an error";
                }
                continue;
            }
            const entry = errorsByAlias.get(alias) ?? {};
            if (path.includes("vulnerabilityAlerts")) {
                if (isGraphqlPermissionOrUnavailableError(errItem)) {
                    entry.vulnForbidden = true;
                } else {
                    entry.vulnError = true;
                }
            } else {
                entry.repoErr = isGraphqlPermissionOrUnavailableError(errItem)
                    ? "Repository not accessible"
                    : "GitHub GraphQL query error";
            }
            errorsByAlias.set(alias, entry);
        }
    }

    const data = isRecord(body.data) ? body.data : null;
    if (data && isRecord(data.rateLimit)) {
        const rl = data.rateLimit;
        if (typeof rl.remaining === "number" && typeof rl.limit === "number") {
            out.rateLimit = {
                remaining: rl.remaining,
                limit: rl.limit,
                reset_at: typeof rl.resetAt === "string" ? rl.resetAt : undefined,
            };
        }
    }

    for (let i = 0; i < repos.length; i++) {
        const repo = repos[i]!;
        const alias = `r${i}`;
        const aliasErr = errorsByAlias.get(alias);
        const rawRepo = data && isRecord(data[alias]) ? data[alias] : null;
        if (!rawRepo) {
            out.repos.set(repo.fullName, {
                info: {
                    owner: repo.owner,
                    name: repo.name,
                    full_name: repo.fullName,
                    url: `https://github.com/${repo.fullName}`,
                },
                pullRequests: [],
                issues: [],
                dependabotAlerts: [],
                dependabotStatus: {
                    source: "github_dependabot",
                    status: "unavailable",
                    detail: aliasErr?.repoErr ?? "Repository not accessible",
                    count: 0,
                },
                error: aliasErr?.repoErr ?? "Repository not accessible",
            });
            continue;
        }

        const info: SourceControlRepoInfo = {
            owner: repo.owner,
            name: repo.name,
            full_name:
                typeof rawRepo.nameWithOwner === "string" ? rawRepo.nameWithOwner : repo.fullName,
            default_branch:
                isRecord(rawRepo.defaultBranchRef) &&
                typeof rawRepo.defaultBranchRef.name === "string"
                    ? rawRepo.defaultBranchRef.name
                    : undefined,
            visibility:
                typeof rawRepo.visibility === "string"
                    ? rawRepo.visibility.toLowerCase()
                    : undefined,
            url:
                typeof rawRepo.url === "string"
                    ? rawRepo.url
                    : `https://github.com/${repo.fullName}`,
            open_issues_count:
                isRecord(rawRepo.openIssues) && typeof rawRepo.openIssues.totalCount === "number"
                    ? rawRepo.openIssues.totalCount
                    : undefined,
        };

        const pullRequests: SourceControlThreadItem[] = [];
        if (isRecord(rawRepo.pullRequests) && Array.isArray(rawRepo.pullRequests.nodes)) {
            for (const node of rawRepo.pullRequests.nodes) {
                const mapped = parseGraphqlPr(node, info.full_name);
                if (mapped) {
                    pullRequests.push(mapped);
                }
            }
        }

        const issues: SourceControlThreadItem[] = [];
        if (isRecord(rawRepo.issues) && Array.isArray(rawRepo.issues.nodes)) {
            for (const node of rawRepo.issues.nodes) {
                const mapped = parseGraphqlIssue(node, info.full_name);
                if (mapped) {
                    issues.push(mapped);
                }
            }
        }

        const dependabotAlerts: SourceControlSecurityAlert[] = [];
        let dependabotStatus: SecurityScannerStatus;
        if (!includeDependabot) {
            dependabotStatus = { source: "github_dependabot", status: "ok", count: 0 };
        } else if (aliasErr?.vulnError) {
            dependabotStatus = {
                source: "github_dependabot",
                status: "error",
                detail: "Failed to load Dependabot alerts",
                count: 0,
            };
        } else if (aliasErr?.vulnForbidden) {
            dependabotStatus = {
                source: "github_dependabot",
                status: "unavailable",
                detail: "Not enabled or app permission not granted",
                count: 0,
            };
        } else if (
            isRecord(rawRepo.vulnerabilityAlerts) &&
            Array.isArray(rawRepo.vulnerabilityAlerts.nodes)
        ) {
            for (const node of rawRepo.vulnerabilityAlerts.nodes) {
                const mapped = parseGraphqlVulnerabilityAlert(node, info.full_name);
                if (mapped) {
                    dependabotAlerts.push(mapped);
                }
            }
            dependabotStatus = {
                source: "github_dependabot",
                status: "ok",
                count: dependabotAlerts.length,
            };
        } else {
            dependabotStatus = {
                source: "github_dependabot",
                status: "unavailable",
                detail: "Dependabot alerts unavailable",
                count: 0,
            };
        }

        out.repos.set(repo.fullName, {
            info,
            pullRequests,
            issues,
            dependabotAlerts,
            dependabotStatus,
            error: aliasErr?.repoErr,
        });
    }

    return out;
}

async function fetchRepoActionsRunsRest(
    repo: RepoSlug,
    token: string,
    fetchImpl: ForgeFetchLike,
): Promise<{ runs: SourceControlCiRunItem[]; ok: boolean; error?: string }> {
    try {
        const res = await fetchJsonWithTimeout(
            fetchImpl,
            `https://api.github.com/repos/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}/actions/runs?per_page=10`,
            {
                method: "GET",
                headers: {
                    Accept: "application/vnd.github+json",
                    Authorization: `Bearer ${token}`,
                    "X-GitHub-Api-Version": "2022-11-28",
                },
            },
            SOURCE_CONTROL_TIMEOUT_MS,
        );
        if (res.status === 403 || res.status === 404) {
            return { runs: [], ok: false };
        }
        if (!res.ok) {
            return { runs: [], ok: false, error: `actions HTTP ${res.status}` };
        }
        const raw = res.data;
        if (!isRecord(raw) || !Array.isArray(raw.workflow_runs)) {
            return { runs: [], ok: true };
        }
        const runs: SourceControlCiRunItem[] = [];
        for (const item of raw.workflow_runs) {
            if (!isRecord(item)) {
                continue;
            }
            const startedAt =
                typeof item.run_started_at === "string"
                    ? item.run_started_at
                    : typeof item.created_at === "string"
                      ? item.created_at
                      : undefined;
            const updatedAt = typeof item.updated_at === "string" ? item.updated_at : undefined;
            const startedMs = startedAt ? Date.parse(startedAt) : Number.NaN;
            const completedMs =
                item.status === "completed" && updatedAt ? Date.parse(updatedAt) : Number.NaN;
            const durationSeconds =
                Number.isFinite(startedMs) &&
                Number.isFinite(completedMs) &&
                completedMs >= startedMs
                    ? Math.round((completedMs - startedMs) / 1000)
                    : undefined;

            const actorRaw = isRecord(item.triggering_actor)
                ? item.triggering_actor
                : isRecord(item.actor)
                  ? item.actor
                  : null;
            const actor: SourceControlActor | undefined =
                actorRaw && typeof actorRaw.login === "string"
                    ? {
                          login: actorRaw.login,
                          avatar_url:
                              typeof actorRaw.avatar_url === "string"
                                  ? actorRaw.avatar_url
                                  : undefined,
                          url:
                              typeof actorRaw.html_url === "string"
                                  ? actorRaw.html_url
                                  : undefined,
                      }
                    : undefined;

            runs.push({
                repo: repo.fullName,
                id: `${repo.fullName}:${String(item.id ?? "")}`,
                name:
                    typeof item.name === "string" && item.name.trim().length > 0
                        ? item.name
                        : "Workflow",
                branch: typeof item.head_branch === "string" ? item.head_branch : undefined,
                sha: typeof item.head_sha === "string" ? item.head_sha : undefined,
                state: mapWorkflowRunState(item.status, item.conclusion),
                event: typeof item.event === "string" ? item.event : undefined,
                actor,
                url: typeof item.html_url === "string" ? item.html_url : undefined,
                started_at: startedAt,
                completed_at: item.status === "completed" ? updatedAt : undefined,
                duration_seconds: durationSeconds,
            });
        }
        return { runs, ok: true };
    } catch (err) {
        console.warn("[source-control] failed to load CI runs", repo.fullName, err);
        return { runs: [], ok: false, error: "failed to load CI runs" };
    }
}

async function fetchRepoRestSecurityAlerts(
    repo: RepoSlug,
    kind: "code_scanning" | "secret",
    token: string,
    fetchImpl: ForgeFetchLike,
    edgeCache: Cache | null,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): Promise<{ alerts: SourceControlSecurityAlert[]; status: SecurityScannerStatus }> {
    const source: SecurityAlertSource =
        kind === "code_scanning" ? "github_code_scanning" : "github_secret_scanning";

    if (await isScannerCachedUnavailable(repo.fullName, kind, edgeCache, nowMs)) {
        return {
            alerts: [],
            status: {
                source,
                status: "unavailable",
                detail: "Not enabled or app permission not granted",
                count: 0,
            },
        };
    }

    const endpoint =
        kind === "code_scanning"
            ? `https://api.github.com/repos/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}/code-scanning/alerts?state=open&per_page=30`
            : `https://api.github.com/repos/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}/secret-scanning/alerts?state=open&per_page=30`;

    try {
        const res = await fetchJsonWithTimeout(
            fetchImpl,
            endpoint,
            {
                method: "GET",
                headers: {
                    Accept: "application/vnd.github+json",
                    Authorization: `Bearer ${token}`,
                    "X-GitHub-Api-Version": "2022-11-28",
                },
            },
            SOURCE_CONTROL_TIMEOUT_MS,
        );
        const rateLimitRemaining = res.headers.get("x-ratelimit-remaining");
        const retryAfter = res.headers.get("retry-after");
        const isRateLimited403 =
            res.status === 403 &&
            (rateLimitRemaining === "0" || (retryAfter !== null && retryAfter.trim().length > 0));
        if (isRateLimited403 || res.status === 429) {
            console.warn("[source-control] GitHub security alerts rate limited", {
                repo: repo.fullName,
                kind,
                status: res.status,
                rateLimitRemaining,
                retryAfter,
            });
            return {
                alerts: [],
                status: {
                    source,
                    status: "error",
                    detail: "GitHub API rate limit exceeded",
                    count: 0,
                },
            };
        }
        if (res.status === 403 || res.status === 404) {
            markScannerUnavailable(repo.fullName, kind, edgeCache, nowMs, waitUntilFn);
            return {
                alerts: [],
                status: {
                    source,
                    status: "unavailable",
                    detail: "Not enabled or app permission not granted",
                    count: 0,
                },
            };
        }
        if (!res.ok) {
            return {
                alerts: [],
                status: {
                    source,
                    status: "error",
                    detail: `HTTP ${res.status}`,
                    count: 0,
                },
            };
        }

        const raw = res.data;
        if (!Array.isArray(raw)) {
            return { alerts: [], status: { source, status: "ok", count: 0 } };
        }

        const alerts: SourceControlSecurityAlert[] = [];
        for (const item of raw) {
            if (!isRecord(item)) {
                continue;
            }
            const num = typeof item.number === "number" ? String(item.number) : "";
            const rule = isRecord(item.rule) ? item.rule : null;
            const title =
                kind === "code_scanning"
                    ? (rule && typeof rule.description === "string" && rule.description) ||
                      (rule && typeof rule.name === "string" && rule.name) ||
                      "Code scanning alert"
                    : typeof item.secret_type_display_name === "string"
                      ? `Exposed secret: ${item.secret_type_display_name}`
                      : "Secret scanning alert";
            const severity =
                kind === "secret"
                    ? "critical"
                    : normalizeSeverity(rule?.security_severity_level ?? rule?.severity);
            const ids = new Set<string>();
            collectAdvisoryIdsFromString(title, ids);
            alerts.push({
                repo: repo.fullName,
                id: `${repo.fullName}:${source}:${num}`,
                advisory_ids: Array.from(ids),
                source,
                kind,
                severity,
                state: "open",
                title,
                url: typeof item.html_url === "string" ? item.html_url : undefined,
                created_at: typeof item.created_at === "string" ? item.created_at : undefined,
            });
        }

        return {
            alerts,
            status: { source, status: "ok", count: alerts.length },
        };
    } catch (err) {
        console.warn("[source-control] failed to query security alerts", repo.fullName, kind, err);
        return {
            alerts: [],
            status: {
                source,
                status: "error",
                detail: "failed to query alerts",
                count: 0,
            },
        };
    }
}

async function fetchSingleRepoViaProvider(
    provider: ForgeProvider,
    repo: RepoSlug,
    state: SourceControlThreadState,
    fetchedAt: string,
    nowMs: number,
    refresh: boolean,
    appId?: number,
): Promise<{
    summary: SourceControlRepoSummary;
    pullRequests: SourceControlThreadItem[];
    issues: SourceControlThreadItem[];
    ciRuns: SourceControlCiRunItem[];
    securityAlerts: SourceControlSecurityAlert[];
    securitySources: SecurityScannerStatus[];
    rateLimit?: SourceControlRateLimit;
    error?: string;
}> {
    const repoRef = makeRepoRef(provider, repo.owner, repo.name);
    const baseRepo: SourceControlRepoInfo = {
        owner: repo.owner,
        name: repo.name,
        full_name: repo.fullName,
        url: `https://github.com/${repo.fullName}`,
    };

    const commonKey = commonRepoCacheKey(appId, repo.fullName);
    const cachedCommon = refresh ? null : await readCommonRepoCache(commonKey, null, nowMs);
    const prPromise = provider.threads
        .list(repoRef, {
            kind: "pull_request",
            state,
            perPage: 30,
            sort: "updated",
            direction: "desc",
        })
        .page();
    const issuePromise = provider.threads
        .list(repoRef, {
            kind: "issue",
            state,
            perPage: 30,
            sort: "updated",
            direction: "desc",
        })
        .page();

    let commonSlice: CommonRepoSlice;
    let prRes: PromiseSettledResult<Page<Thread>>;
    let issueRes: PromiseSettledResult<Page<Thread>>;

    if (cachedCommon) {
        [prRes, issueRes] = await Promise.allSettled([prPromise, issuePromise]);
        commonSlice = cachedCommon;
    } else {
        const [settledPr, settledIssue, repoRes, ciRes, ...alertResults] = await Promise.allSettled(
            [
                prPromise,
                issuePromise,
                provider.repos.get(repoRef),
                provider.ci.runs(repoRef, { perPage: 15 }).page(),
                ...SECURITY_ALERT_KINDS.map((kind) =>
                    provider.securityAlerts
                        .list(repoRef, { kind, state: "open", perPage: 30 })
                        .page(),
                ),
            ],
        );
        prRes = settledPr;
        issueRes = settledIssue;

        const commonErrors: string[] = [];
        let repoInfo: SourceControlRepoInfo = baseRepo;
        let repoOk = false;

        if (repoRes.status === "fulfilled") {
            repoOk = true;
            const r = repoRes.value;
            repoInfo = {
                owner: r.ref.owner,
                name: r.ref.name,
                full_name: `${r.ref.owner}/${r.ref.name}`,
                default_branch: r.defaultBranch,
                visibility: r.visibility,
                url: r.url ?? baseRepo.url,
                open_issues_count: r.openIssueCount,
            };
        } else {
            console.warn("[source-control] provider failed to load repository", repo.fullName, repoRes.reason);
            commonErrors.push("repo: failed to load repository");
        }

        let ciRateLimit: SourceControlRateLimit | undefined;
        let ciOk = false;
        const ciRuns: SourceControlCiRunItem[] = [];
        if (ciRes.status === "fulfilled") {
            ciOk = true;
            ciRateLimit = mapRateLimit(ciRes.value.rateLimit);
            for (const run of ciRes.value.items) {
                ciRuns.push(mapCiRun(run, repoInfo.full_name));
            }
        } else if (!isUnavailableAlertError(ciRes.reason)) {
            console.warn("[source-control] provider failed to load CI runs", repo.fullName, ciRes.reason);
            commonErrors.push("ci: failed to load CI runs");
        }

        const securityAlerts: SourceControlSecurityAlert[] = [];
        const securitySources: SecurityScannerStatus[] = [];

        for (let i = 0; i < SECURITY_ALERT_KINDS.length; i++) {
            const kind: GitHubAlertKind = SECURITY_ALERT_KINDS[i]!;
            const source = mapAlertKindToSource(kind);
            const settled = alertResults[i];
            if (!settled) {
                continue;
            }
            if (settled.status === "fulfilled") {
                const mapped = settled.value.items.map((a) =>
                    mapSecurityAlert(a, repoInfo.full_name),
                );
                securityAlerts.push(...mapped);
                securitySources.push({
                    source,
                    status: "ok",
                    count: mapped.length,
                });
            } else if (isUnavailableAlertError(settled.reason)) {
                securitySources.push({
                    source,
                    status: "unavailable",
                    detail: "Not enabled or app permission not granted",
                    count: 0,
                });
            } else {
                console.warn(
                    "[source-control] provider failed to query security alerts",
                    repo.fullName,
                    kind,
                    settled.reason,
                );
                securitySources.push({
                    source,
                    status: "error",
                    detail: "failed to query alerts",
                    count: 0,
                });
            }
        }

        commonSlice = {
            fetched_at: fetchedAt,
            repo: repoInfo,
            repo_ok: repoOk,
            ci_runs: ciRuns,
            ci_ok: ciOk,
            ci_rate_limit: ciRateLimit,
            security_alerts: sortSecurityAlertsBySeverity(securityAlerts),
            security_sources: securitySources,
            errors: commonErrors,
        };

        if (repoOk || ciOk || securityAlerts.length > 0) {
            const hasCommonErrors =
                commonErrors.length > 0 || securitySources.some((s) => s.status === "error");
            writeCommonRepoCache(
                commonKey,
                commonSlice,
                hasCommonErrors ? SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS : SOURCE_CONTROL_CACHE_TTL_MS,
                null,
                nowMs,
            );
        }
    }

    const errors: string[] = [...commonSlice.errors];
    let successCount = (commonSlice.repo_ok ? 1 : 0) + (commonSlice.ci_ok ? 1 : 0);

    let prPage: Page<Thread> | null = null;
    const pullRequests: SourceControlThreadItem[] = [];
    if (prRes.status === "fulfilled") {
        successCount++;
        prPage = prRes.value;
        for (const item of prRes.value.items) {
            pullRequests.push(mapThread(item, commonSlice.repo.full_name));
        }
    } else {
        console.warn("[source-control] provider failed to load pull requests", repo.fullName, prRes.reason);
        errors.push("pulls: failed to load pull requests");
    }

    let issuePage: Page<Thread> | null = null;
    const issues: SourceControlThreadItem[] = [];
    if (issueRes.status === "fulfilled") {
        successCount++;
        issuePage = issueRes.value;
        for (const item of issueRes.value.items) {
            if (item.kind === "issue") {
                issues.push(mapThread(item, commonSlice.repo.full_name));
            }
        }
    } else {
        console.warn("[source-control] provider failed to load issues", repo.fullName, issueRes.reason);
        errors.push("issues: failed to load issues");
    }

    // Align `open_issues_count` semantics with GraphQL (`issues(states: [OPEN]) { totalCount }`),
    // which counts open issues only and excludes pull requests.
    let alignedOpenIssuesCount = commonSlice.repo.open_issues_count;
    if (state === "open" && issuePage) {
        if (typeof issuePage.total === "number") {
            alignedOpenIssuesCount = issuePage.total;
        } else if (!issuePage.cursor) {
            alignedOpenIssuesCount = issues.length;
        } else if (typeof alignedOpenIssuesCount === "number" && prPage) {
            const openPrCount =
                typeof prPage.total === "number" ? prPage.total : pullRequests.length;
            alignedOpenIssuesCount = Math.max(issues.length, alignedOpenIssuesCount - openPrCount);
        }
        commonSlice.repo.open_issues_count = alignedOpenIssuesCount;
    }

    const available = successCount > 0;
    const summary: SourceControlRepoSummary = {
        ...commonSlice.repo,
        open_issues_count: alignedOpenIssuesCount,
        available,
        error: errors.length > 0 ? errors.join(" · ") : undefined,
        pull_request_count: pullRequests.length,
        issue_count: issues.length,
        security_alert_count: commonSlice.security_alerts.length,
        security_sources: commonSlice.security_sources,
        latest_ci_state: commonSlice.ci_runs[0]?.state,
    };

    return {
        summary,
        pullRequests,
        issues,
        ciRuns: commonSlice.ci_runs,
        securityAlerts: commonSlice.security_alerts,
        securitySources: commonSlice.security_sources,
        rateLimit: pickLatestRateLimit([prPage, issuePage]) ?? commonSlice.ci_rate_limit,
        error: summary.error,
    };
}

export interface FetchSourceControlOptions {
    state?: SourceControlThreadState;
    refresh?: boolean;
    revalidate?: boolean;
    nowMs?: number;
    cacheOrigin?: string;
    waitUntil?: (promise: Promise<unknown>) => void;
    provider?: ForgeProvider;
    fetchImpl?: ForgeFetchLike;
}

function buildSnapshotCacheKey(config: SourceControlConfig, state: SourceControlThreadState): string {
    const repoListKey = config.repos.map((r) => r.fullName.toLowerCase()).join(",");
    return `${repoListKey}:${state}:${config.readOnly ? "ro" : "rw"}`;
}

/**
 * Fast cache-only read (Memory -> Edge -> D1) used by SSR `useAsyncData` so cached snapshots
 * hydrate directly in the initial HTML with zero layout shift while cache misses never block SSR.
 */
export async function readCachedSourceControlSnapshot(
    env: EnvRecord,
    options?: {
        state?: SourceControlThreadState;
        nowMs?: number;
        revalidate?: boolean;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<SourceControlSnapshot | null> {
    const state = options?.state ?? "open";
    const nowMs = options?.nowMs ?? Date.now();
    const config = resolveSourceControlConfig(env);
    if (!config.configured) {
        return null;
    }
    const cacheKey = buildSnapshotCacheKey(config, state);
    const hit = await readSwrCache<SourceControlSnapshot>({
        namespace: "snapshot",
        key: cacheKey,
        nowMs,
        staleGraceMs: SOURCE_CONTROL_STALE_GRACE_MS,
        env,
        useEdgeCache: true,
        waitUntil: options?.waitUntil,
    });
    if (!hit) {
        return null;
    }
    // Cache-only reads (e.g. SSR `cache_only=1`) do NOT trigger background full revalidation
    // by default to avoid double-revalidation storms with subsequent CSR refreshes.
    if (hit.stale && options?.revalidate === true && options?.waitUntil) {
        scheduleSwrRevalidation({
            namespace: "snapshot",
            key: cacheKey,
            nowMs,
            env,
            waitUntil: options.waitUntil,
            task: () =>
                fetchSourceControlSnapshot(env, {
                    state,
                    refresh: true,
                    nowMs,
                    waitUntil: options.waitUntil,
                }),
        });
    }
    return {
        ...hit.value,
        cached: true,
        stale: hit.stale,
    };
}

async function fetchLiveSourceControlSnapshot(
    env: EnvRecord,
    config: SourceControlConfig,
    state: SourceControlThreadState,
    nowMs: number,
    options?: FetchSourceControlOptions,
): Promise<SourceControlSnapshot> {
    const fetchedAt = new Date(nowMs).toISOString();
    const edgeCache = options?.provider || options?.fetchImpl ? null : getEdgeCache();

    const allSummaries: SourceControlRepoSummary[] = [];
    const allPullRequests: SourceControlThreadItem[] = [];
    const allIssues: SourceControlThreadItem[] = [];
    const allCiRuns: SourceControlCiRunItem[] = [];
    const allSecurityAlerts: SourceControlSecurityAlert[] = [];
    const allSecuritySources: SecurityScannerStatus[] = [];
    const repoErrors: string[] = [];
    let rateLimit: SourceControlRateLimit | undefined;

    if (options?.provider) {
        const results = await Promise.all(
            config.repos.map((repo) =>
                fetchSingleRepoViaProvider(
                    options.provider!,
                    repo,
                    state,
                    fetchedAt,
                    nowMs,
                    options.refresh === true,
                    config.appId,
                ),
            ),
        );
        for (const r of results) {
            allSummaries.push(r.summary);
            allPullRequests.push(...r.pullRequests);
            allIssues.push(...r.issues);
            allCiRuns.push(...r.ciRuns);
            allSecurityAlerts.push(...r.securityAlerts);
            allSecuritySources.push(...r.securitySources);
            if (!rateLimit && r.rateLimit) {
                rateLimit = r.rateLimit;
            }
            if (r.error) {
                repoErrors.push(`${r.summary.name}: ${r.error}`);
            }
        }
    } else {
        const fetchImpl = createGitHubUserAgentFetch(options?.fetchImpl);
        // Group repositories by owner so each owner shares 1 installation token and 1 GraphQL POST.
        const reposByOwner = new Map<string, RepoSlug[]>();
        for (const repo of config.repos) {
            const ownerKey = repo.owner.toLowerCase();
            const bucket = reposByOwner.get(ownerKey) ?? [];
            bucket.push(repo);
            reposByOwner.set(ownerKey, bucket);
        }

        const summaryByRepo = new Map<string, SourceControlRepoSummary>();

        await Promise.all(
            Array.from(reposByOwner.values()).map(async (ownerRepos) => {
                const firstRepo = ownerRepos[0]!;
                let token: string;
                try {
                    token = await getCachedInstallationToken(config, {
                        fetchImpl: options?.fetchImpl,
                        waitUntil: options?.waitUntil,
                        nowMs,
                        repo: firstRepo,
                    });
                } catch (err) {
                    console.warn(
                        "[source-control] failed to authenticate owner installation",
                        firstRepo.owner,
                        err,
                    );
                    const msg =
                        err instanceof SourceControlError &&
                        err.code === "github_app_not_installed"
                            ? err.message
                            : `Failed to authenticate for ${firstRepo.owner}`;
                    for (const repo of ownerRepos) {
                        summaryByRepo.set(repo.fullName, {
                            owner: repo.owner,
                            name: repo.name,
                            full_name: repo.fullName,
                            url: `https://github.com/${repo.fullName}`,
                            available: false,
                            error: msg,
                            pull_request_count: 0,
                            issue_count: 0,
                            security_alert_count: 0,
                        });
                        repoErrors.push(`${repo.name}: ${msg}`);
                    }
                    return;
                }

                const cachedCommonByRepo = new Map<string, CommonRepoSlice | null>();
                if (options?.refresh === true) {
                    for (const repo of ownerRepos) {
                        cachedCommonByRepo.set(repo.fullName, null);
                    }
                } else {
                    const loaded = await Promise.all(
                        ownerRepos.map(async (repo) => ({
                            fullName: repo.fullName,
                            slice: await readCommonRepoCache(
                                commonRepoCacheKey(config.appId, repo.fullName),
                                edgeCache,
                                nowMs,
                            ),
                        })),
                    );
                    for (const entry of loaded) {
                        cachedCommonByRepo.set(entry.fullName, entry.slice);
                    }
                }

                const uncachedCommonRepos = ownerRepos.filter(
                    (repo) => !cachedCommonByRepo.get(repo.fullName),
                );
                const needDependabot = uncachedCommonRepos.length > 0;

                const gqlPromise = fetchOwnerReposViaGraphQL(
                    ownerRepos,
                    state,
                    needDependabot,
                    token,
                    fetchImpl,
                );

                // Overlap REST CI runs + code/secret scanning only for repos without fresh common cache.
                const restCommonPromise = Promise.all(
                    uncachedCommonRepos.map(async (repo) => {
                        const [ciRes, codeScanRes, secretScanRes] = await Promise.all([
                            fetchRepoActionsRunsRest(repo, token, fetchImpl),
                            fetchRepoRestSecurityAlerts(
                                repo,
                                "code_scanning",
                                token,
                                fetchImpl,
                                edgeCache,
                                nowMs,
                                options?.waitUntil,
                            ),
                            fetchRepoRestSecurityAlerts(
                                repo,
                                "secret",
                                token,
                                fetchImpl,
                                edgeCache,
                                nowMs,
                                options?.waitUntil,
                            ),
                        ]);
                        return { repo, ciRes, codeScanRes, secretScanRes };
                    }),
                );

                const [gqlResult, restCommonList] = await Promise.all([
                    gqlPromise,
                    restCommonPromise,
                ]);

                if (gqlResult.rateLimit && !rateLimit) {
                    rateLimit = gqlResult.rateLimit;
                }

                const restByRepo = new Map(restCommonList.map((entry) => [entry.repo.fullName, entry]));

                for (const repo of ownerRepos) {
                    const gqlRepo = gqlResult.repos.get(repo.fullName);
                    const cachedCommon = cachedCommonByRepo.get(repo.fullName) ?? null;
                    const rest = restByRepo.get(repo.fullName);

                    const baseInfo: SourceControlRepoInfo = gqlRepo?.info ??
                        cachedCommon?.repo ?? {
                            owner: repo.owner,
                            name: repo.name,
                            full_name: repo.fullName,
                            url: `https://github.com/${repo.fullName}`,
                        };

                    const prs = gqlRepo?.pullRequests ?? [];
                    const issues = gqlRepo?.issues ?? [];
                    const errors: string[] = [];
                    if (gqlResult.fatalError) {
                        errors.push(gqlResult.fatalError);
                    }
                    if (gqlRepo?.error) {
                        errors.push(gqlRepo.error);
                    }

                    let ciRuns: SourceControlCiRunItem[];
                    let secAlerts: SourceControlSecurityAlert[];
                    let secSources: SecurityScannerStatus[];
                    let ciOk: boolean;

                    if (cachedCommon && !rest) {
                        ciRuns = cachedCommon.ci_runs;
                        secAlerts = cachedCommon.security_alerts;
                        secSources = cachedCommon.security_sources;
                        ciOk = cachedCommon.ci_ok;
                    } else {
                        ciRuns = rest?.ciRes.runs ?? [];
                        ciOk = rest?.ciRes.ok ?? false;
                        if (rest?.ciRes.error) {
                            errors.push(rest.ciRes.error);
                        }
                        secAlerts = sortSecurityAlertsBySeverity([
                            ...(gqlRepo?.dependabotAlerts ?? []),
                            ...(rest?.codeScanRes.alerts ?? []),
                            ...(rest?.secretScanRes.alerts ?? []),
                        ]);
                        secSources = [
                            gqlRepo?.dependabotStatus ?? {
                                source: "github_dependabot",
                                status: "unavailable",
                                count: 0,
                            },
                            rest?.codeScanRes.status ?? {
                                source: "github_code_scanning",
                                status: "unavailable",
                                count: 0,
                            },
                            rest?.secretScanRes.status ?? {
                                source: "github_secret_scanning",
                                status: "unavailable",
                                count: 0,
                            },
                        ];

                        if (!gqlResult.fatalError && (!gqlRepo?.error || ciOk)) {
                            const hasCommonError =
                                Boolean(gqlRepo?.error) ||
                                Boolean(rest?.ciRes.error) ||
                                secSources.some((s) => s.status === "error");
                            writeCommonRepoCache(
                                commonRepoCacheKey(config.appId, repo.fullName),
                                {
                                    fetched_at: fetchedAt,
                                    repo: baseInfo,
                                    repo_ok: Boolean(gqlRepo && !gqlRepo.error),
                                    ci_runs: ciRuns,
                                    ci_ok: ciOk,
                                    ci_rate_limit: gqlResult.rateLimit,
                                    security_alerts: secAlerts,
                                    security_sources: secSources,
                                    errors: [],
                                },
                                hasCommonError
                                    ? SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS
                                    : SOURCE_CONTROL_CACHE_TTL_MS,
                                edgeCache,
                                nowMs,
                                options?.waitUntil,
                            );
                        }
                    }

                    const available = Boolean((gqlRepo && !gqlRepo.error) || ciOk);
                    const errorText = errors.length > 0 ? errors.join(" · ") : undefined;
                    if (errorText) {
                        repoErrors.push(`${repo.name}: ${errorText}`);
                    }

                    summaryByRepo.set(repo.fullName, {
                        ...baseInfo,
                        available,
                        error: errorText,
                        pull_request_count: prs.length,
                        issue_count: issues.length,
                        security_alert_count: secAlerts.length,
                        security_sources: secSources,
                        latest_ci_state: ciRuns[0]?.state,
                    });

                    allPullRequests.push(...prs);
                    allIssues.push(...issues);
                    allCiRuns.push(...ciRuns);
                    allSecurityAlerts.push(...secAlerts);
                    allSecuritySources.push(...secSources);
                }
            }),
        );

        // Preserve configured repository order for stable UI rendering.
        for (const repo of config.repos) {
            const summary = summaryByRepo.get(repo.fullName);
            if (summary) {
                allSummaries.push(summary);
            }
        }
    }

    sortThreadsDesc(allPullRequests);
    sortThreadsDesc(allIssues);
    sortCiRunsDesc(allCiRuns);
    const sortedAlerts = sortSecurityAlertsBySeverity(allSecurityAlerts);
    const aggregatedSources = aggregateScannerStatuses(allSecuritySources);
    const dependencyPrs = allPullRequests.filter((pr) => pr.is_dependency_pr);

    const primarySummary = allSummaries[0];
    const primaryRepo: SourceControlRepoInfo = primarySummary
        ? {
              owner: primarySummary.owner,
              name: primarySummary.name,
              full_name: primarySummary.full_name,
              default_branch: primarySummary.default_branch,
              visibility: primarySummary.visibility,
              url: primarySummary.url,
              open_issues_count: primarySummary.open_issues_count,
          }
        : {
              owner: config.repoOwner,
              name: config.repoName,
              full_name: config.repoFullName,
              url: `https://github.com/${config.repoFullName}`,
          };

    const available = allSummaries.some((s) => s.available);
    const snapshot: SourceControlSnapshot = {
        configured: true,
        available,
        can_write: !config.readOnly,
        fetched_at: fetchedAt,
        cached: false,
        stale: false,
        error: repoErrors.length > 0 ? repoErrors.join(" · ") : undefined,
        state,
        repo: primaryRepo,
        repos: allSummaries,
        rate_limit: rateLimit,
        pull_requests: allPullRequests,
        issues: allIssues,
        dependency_prs: dependencyPrs,
        ci_runs: allCiRuns,
        security_alerts: sortedAlerts,
        security_sources: aggregatedSources,
    };

    if (available) {
        const isDegraded =
            Boolean(snapshot.error) ||
            snapshot.repos.some((r) => !r.available || Boolean(r.error)) ||
            snapshot.security_sources.some((s) => s.status === "error");
        writeSwrCache({
            namespace: "snapshot",
            key: buildSnapshotCacheKey(config, state),
            value: snapshot,
            nowMs,
            ttlMs: isDegraded ? SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS : SOURCE_CONTROL_CACHE_TTL_MS,
            staleGraceMs: SOURCE_CONTROL_STALE_GRACE_MS,
            env,
            useEdgeCache: !options?.provider && !options?.fetchImpl,
            waitUntil: options?.waitUntil,
        });
    }

    return snapshot;
}

export async function fetchSourceControlSnapshot(
    env: EnvRecord,
    options?: FetchSourceControlOptions,
): Promise<SourceControlSnapshot> {
    const state = options?.state ?? "open";
    const nowMs = options?.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();
    const config = resolveSourceControlConfig(env);

    const baseRepo: SourceControlRepoInfo = {
        owner: config.repoOwner,
        name: config.repoName,
        full_name: config.repoFullName,
        url: `https://github.com/${config.repoFullName}`,
    };

    if (!options?.provider && !config.configured) {
        return {
            configured: false,
            available: false,
            can_write: false,
            fetched_at: fetchedAt,
            cached: false,
            error: config.error,
            missing_env: config.missingEnv,
            state,
            repo: baseRepo,
            repos: config.repos.map((r) => ({
                owner: r.owner,
                name: r.name,
                full_name: r.fullName,
                url: `https://github.com/${r.fullName}`,
                available: false,
                pull_request_count: 0,
                issue_count: 0,
                security_alert_count: 0,
            })),
            pull_requests: [],
            issues: [],
            dependency_prs: [],
            ci_runs: [],
            security_alerts: [],
            security_sources: [],
        };
    }

    const cacheKey = buildSnapshotCacheKey(config, state);
    if (!options?.refresh) {
        const hit = await readSwrCache<SourceControlSnapshot>({
            namespace: "snapshot",
            key: cacheKey,
            nowMs,
            staleGraceMs: SOURCE_CONTROL_STALE_GRACE_MS,
            env,
            useEdgeCache: !options?.provider && !options?.fetchImpl,
            waitUntil: options?.waitUntil,
        });
        if (hit) {
            if (hit.stale && options?.revalidate !== false) {
                scheduleSwrRevalidation({
                    namespace: "snapshot",
                    key: cacheKey,
                    nowMs,
                    env,
                    waitUntil: options?.waitUntil,
                    task: () =>
                        fetchLiveSourceControlSnapshot(env, config, state, nowMs, {
                            ...options,
                            refresh: true,
                        }),
                });
            }
            return {
                ...hit.value,
                cached: true,
                stale: hit.stale,
            };
        }
    }

    return fetchLiveSourceControlSnapshot(env, config, state, nowMs, options);
}

export function filterSourceControlSnapshot(
    snapshot: SourceControlSnapshot,
    repo?: string,
): SourceControlSnapshot {
    const repoFilter = repo?.trim().toLowerCase();
    if (!repoFilter) {
        return snapshot;
    }
    const matches = (itemRepo: string | undefined) =>
        (itemRepo ?? "").toLowerCase() === repoFilter;
    const filteredRepos = snapshot.repos.filter((r) => matches(r.full_name));
    const filteredAlerts = snapshot.security_alerts.filter((a) => matches(a.repo));

    const perRepoSources = filteredRepos.flatMap((r) => r.security_sources ?? []);
    let filteredSecuritySources: SecurityScannerStatus[];
    if (perRepoSources.length > 0) {
        filteredSecuritySources = aggregateScannerStatuses(perRepoSources);
    } else {
        const countBySource = new Map<SecurityAlertSource, number>();
        for (const alert of filteredAlerts) {
            countBySource.set(alert.source, (countBySource.get(alert.source) ?? 0) + 1);
        }
        filteredSecuritySources = snapshot.security_sources.map((src) => ({
            ...src,
            count: countBySource.get(src.source) ?? 0,
        }));
    }

    const primaryRepo: SourceControlRepoInfo = filteredRepos[0]
        ? {
              owner: filteredRepos[0].owner,
              name: filteredRepos[0].name,
              full_name: filteredRepos[0].full_name,
              default_branch: filteredRepos[0].default_branch,
              visibility: filteredRepos[0].visibility,
              url: filteredRepos[0].url,
              open_issues_count: filteredRepos[0].open_issues_count,
          }
        : snapshot.repo;

    return {
        ...snapshot,
        repo: primaryRepo,
        repos: filteredRepos,
        pull_requests: snapshot.pull_requests.filter((p) => matches(p.repo)),
        issues: snapshot.issues.filter((i) => matches(i.repo)),
        dependency_prs: snapshot.dependency_prs.filter((p) => matches(p.repo)),
        ci_runs: snapshot.ci_runs.filter((c) => matches(c.repo)),
        security_alerts: filteredAlerts,
        security_sources: filteredSecuritySources,
    };
}

export interface CreateRepositoryIssueInput {
    title: string;
    body: string;
    labels?: string[];
}

export interface CreatedRepositoryIssue {
    repo: string;
    number: number;
    url: string;
    title: string;
    created_at: string;
}

export async function createRepositoryIssue(
    env: EnvRecord,
    input: CreateRepositoryIssueInput,
    options?: {
        provider?: ForgeProvider;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<CreatedRepositoryIssue> {
    const config = resolveSourceControlConfig(env);
    if (!options?.provider && !config.configured) {
        throw new SourceControlError(
            503,
            "source_control_unconfigured",
            config.error ?? "GitHub App credentials are not configured.",
        );
    }
    if (config.readOnly) {
        throw new SourceControlError(
            403,
            "source_control_read_only",
            "Source Control is configured in read-only mode (FORGES_GITHUB_READ_ONLY).",
        );
    }

    const title = input.title.trim();
    if (!title) {
        throw new SourceControlError(400, "invalid_title", "Issue title is required.");
    }

    const labels = (input.labels ?? [])
        .map((label) => label.trim())
        .filter((label) => label.length > 0)
        .slice(0, 10);

    const provider =
        options?.provider ?? createSourceControlProvider(config, { readOnly: false });
    const repoRef = makeRepoRef(provider, config.repoOwner, config.repoName);

    try {
        const created = await provider.threads.create(repoRef, {
            kind: "issue",
            title,
            body: input.body,
            labels: labels.length > 0 ? labels : undefined,
        });
        const issueNumber = Number.parseInt(created.ref.number, 10);
        const issueUrl =
            created.url ?? `https://github.com/${config.repoFullName}/issues/${created.ref.number}`;

        await invalidateSourceControlSnapshotCache(config.repoFullName, {
            env,
            config,
            waitUntil: options?.waitUntil,
        });

        return {
            repo: config.repoFullName,
            number: Number.isFinite(issueNumber) ? issueNumber : 0,
            url: issueUrl,
            title: created.title,
            created_at: (created.createdAt ?? new Date()).toISOString(),
        };
    } catch (err) {
        if (err instanceof SourceControlError) {
            throw err;
        }
        const name = getErrorName(err);
        if (
            name === "ReadOnlyError" ||
            name === "ForbiddenError" ||
            name === "InsufficientScopeError"
        ) {
            throw new SourceControlError(
                403,
                "github_issue_forbidden",
                "GitHub App does not have permission to create issues on this repository.",
            );
        }
        console.warn("[source-control] failed to create GitHub issue", config.repoFullName, err);
        throw new SourceControlError(
            502,
            "github_issue_create_failed",
            "Failed to create GitHub issue.",
        );
    }
}
