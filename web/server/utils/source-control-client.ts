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
    SourceControlChecksSummary,
    SourceControlCiRunItem,
    SourceControlRateLimit,
    SourceControlRepoInfo,
    SourceControlSecurityAlert,
    SourceControlSnapshot,
    SourceControlThreadItem,
    SourceControlThreadState,
} from "../../shared/types/source-control";
import { sortSecurityAlertsBySeverity } from "../../shared/utils/security-alerts";
import { type EnvRecord, isRecord, readEnvString } from "./env";

export const DEFAULT_SOURCE_CONTROL_REPO = "liria24/voicett";
export const SOURCE_CONTROL_CACHE_TTL_MS = 120_000;
export const SOURCE_CONTROL_USER_AGENT = "voicett-admin/1.0 (+https://voicett.liria.me)";
const SOURCE_CONTROL_TIMEOUT_MS = 10_000;
const DEFAULT_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";
const GITHUB_JWT_LIFETIME_SECONDS = 540;
const GITHUB_TOKEN_REFRESH_MARGIN_MS = 60_000;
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
    appId?: number;
    privateKey?: string;
    installationId?: number;
    readOnly: boolean;
}

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

interface CommonSourceControlSlice {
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

const snapshotMemoryCache = new Map<string, MemoryCacheEntry<SourceControlSnapshot>>();
const commonMemoryCache = new Map<string, MemoryCacheEntry<CommonSourceControlSlice>>();
const installationTokenCache = new Map<string, CachedInstallationToken>();
const rsaSigningKeyCache = new Map<string, CryptoKey>();

function setBoundedMap<V>(map: Map<string, V>, key: string, value: V, maxSize = MAX_SC_CACHE_ENTRIES): void {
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
        `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/source-control-v2/${namespace}/${encodeURIComponent(cacheKey)}`,
    );
}

function computeRemainingExpiry(fetchedAtIso: string, ttlMs: number, nowMs: number): number {
    const parsed = Date.parse(fetchedAtIso);
    if (!Number.isFinite(parsed)) {
        return nowMs + ttlMs;
    }
    return parsed + ttlMs;
}

async function readSnapshotCache(
    cacheKey: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<SourceControlSnapshot | null> {
    const hit = snapshotMemoryCache.get(cacheKey);
    if (hit && hit.expiresAt > nowMs) {
        return hit.value;
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeCacheRequest("snapshot", cacheKey));
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as SourceControlSnapshot;
                const expiresAt = computeRemainingExpiry(
                    parsed.fetched_at,
                    SOURCE_CONTROL_CACHE_TTL_MS,
                    nowMs,
                );
                if (expiresAt > nowMs) {
                    setBoundedMap(snapshotMemoryCache, cacheKey, { value: parsed, expiresAt });
                    return parsed;
                }
            }
        } catch {
            // Fall through to live fetch on edge cache errors.
        }
    }
    return null;
}

function writeSnapshotCache(
    cacheKey: string,
    edgeCache: Cache | null,
    value: SourceControlSnapshot,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    const expiresAt = nowMs + SOURCE_CONTROL_CACHE_TTL_MS;
    setBoundedMap(snapshotMemoryCache, cacheKey, { value, expiresAt });
    if (edgeCache) {
        const maxAgeSeconds = Math.max(1, Math.floor(SOURCE_CONTROL_CACHE_TTL_MS / 1000));
        const putWork = edgeCache
            .put(
                edgeCacheRequest("snapshot", cacheKey),
                new Response(JSON.stringify(value), {
                    headers: {
                        "Content-Type": "application/json",
                        "Cache-Control": `public, max-age=${maxAgeSeconds}`,
                    },
                }),
            )
            .catch(() => undefined);
        if (waitUntilFn) {
            waitUntilFn(putWork);
        } else {
            void putWork;
        }
    }
}

async function readCommonSliceCache(
    repoFullName: string,
    edgeCache: Cache | null,
    nowMs: number,
): Promise<CommonSourceControlSlice | null> {
    const hit = commonMemoryCache.get(repoFullName);
    if (hit && hit.expiresAt > nowMs) {
        return hit.value;
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeCacheRequest("common", repoFullName));
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as CommonSourceControlSlice;
                const expiresAt = computeRemainingExpiry(
                    parsed.fetched_at,
                    SOURCE_CONTROL_CACHE_TTL_MS,
                    nowMs,
                );
                if (expiresAt > nowMs) {
                    setBoundedMap(commonMemoryCache, repoFullName, { value: parsed, expiresAt });
                    return parsed;
                }
            }
        } catch {
            // Fall through to live fetch on edge cache errors.
        }
    }
    return null;
}

function writeCommonSliceCache(
    repoFullName: string,
    edgeCache: Cache | null,
    value: CommonSourceControlSlice,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    const expiresAt = nowMs + SOURCE_CONTROL_CACHE_TTL_MS;
    setBoundedMap(commonMemoryCache, repoFullName, { value, expiresAt });
    if (edgeCache) {
        const maxAgeSeconds = Math.max(1, Math.floor(SOURCE_CONTROL_CACHE_TTL_MS / 1000));
        const putWork = edgeCache
            .put(
                edgeCacheRequest("common", repoFullName),
                new Response(JSON.stringify(value), {
                    headers: {
                        "Content-Type": "application/json",
                        "Cache-Control": `public, max-age=${maxAgeSeconds}`,
                    },
                }),
            )
            .catch(() => undefined);
        if (waitUntilFn) {
            waitUntilFn(putWork);
        } else {
            void putWork;
        }
    }
}

export function resetSourceControlCacheForTest(): void {
    snapshotMemoryCache.clear();
    commonMemoryCache.clear();
    installationTokenCache.clear();
    rsaSigningKeyCache.clear();
}

export function invalidateSourceControlSnapshotCache(repoFullName?: string): void {
    if (!repoFullName) {
        snapshotMemoryCache.clear();
        commonMemoryCache.clear();
        return;
    }
    commonMemoryCache.delete(repoFullName);
    for (const key of snapshotMemoryCache.keys()) {
        if (key.startsWith(`${repoFullName}:`)) {
            snapshotMemoryCache.delete(key);
        }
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

export function resolveSourceControlConfig(env: EnvRecord): SourceControlConfig {
    const repo = parseRepoSlug(readEnvString(env, "FORGES_GITHUB_REPO"));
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

    if (!repo.valid) {
        return {
            configured: false,
            missingEnv,
            error: "FORGES_GITHUB_REPO must be formatted as owner/name.",
            repoOwner: repo.owner,
            repoName: repo.name,
            repoFullName: repo.fullName,
            readOnly,
        };
    }

    if (missingEnv.length > 0) {
        return {
            configured: false,
            missingEnv,
            error: `Missing GitHub App configuration: ${missingEnv.join(", ")}.`,
            repoOwner: repo.owner,
            repoName: repo.name,
            repoFullName: repo.fullName,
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
            repoOwner: repo.owner,
            repoName: repo.name,
            repoFullName: repo.fullName,
            readOnly,
        };
    }

    if (!privateKey.includes("BEGIN") || !privateKey.includes("PRIVATE KEY")) {
        return {
            configured: false,
            missingEnv: [],
            error: "FORGES_GITHUB_PRIVATE_KEY must be a valid PEM private key.",
            repoOwner: repo.owner,
            repoName: repo.name,
            repoFullName: repo.fullName,
            readOnly,
        };
    }

    return {
        configured: true,
        missingEnv: [],
        repoOwner: repo.owner,
        repoName: repo.name,
        repoFullName: repo.fullName,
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

async function signGitHubAppJwt(appId: number, privateKeyPem: string, nowMs: number): Promise<string> {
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

/**
 * Exchanges & caches GitHub App Installation Access Tokens (1h lifetime) across requests in
 * per-isolate memory + Cloudflare `caches.default` (resolved values only, no cross-request
 * Promise sharing) so every request avoids RSA signing + POST /access_tokens round-trips.
 */
export async function getCachedInstallationToken(
    config: SourceControlConfig,
    options?: {
        fetchImpl?: ForgeFetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
        nowMs?: number;
        timeoutMs?: number;
    },
): Promise<string> {
    if (!config.configured || !config.appId || !config.privateKey || !config.installationId) {
        throw new SourceControlError(
            503,
            "source_control_unconfigured",
            config.error ?? "GitHub App credentials are not configured.",
        );
    }
    const nowMs = options?.nowMs ?? Date.now();
    const tokenKey = `${config.appId}:${config.installationId}`;
    const mem = installationTokenCache.get(tokenKey);
    if (mem && mem.expiresAtMs - GITHUB_TOKEN_REFRESH_MARGIN_MS > nowMs) {
        return mem.token;
    }

    const edgeCache = options?.fetchImpl ? null : getEdgeCache();
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeCacheRequest("install-token", tokenKey));
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as Partial<CachedInstallationToken>;
                if (
                    typeof parsed.token === "string" &&
                    parsed.token.length > 0 &&
                    typeof parsed.expiresAtMs === "number" &&
                    parsed.expiresAtMs - GITHUB_TOKEN_REFRESH_MARGIN_MS > nowMs
                ) {
                    const entry: CachedInstallationToken = {
                        token: parsed.token,
                        expiresAtMs: parsed.expiresAtMs,
                    };
                    setBoundedMap(installationTokenCache, tokenKey, entry, 8);
                    return entry.token;
                }
            }
        } catch {
            // Fall through to live token exchange on edge cache errors.
        }
    }

    const jwt = await signGitHubAppJwt(config.appId, config.privateKey, nowMs);
    const fetchImpl = createGitHubUserAgentFetch(options?.fetchImpl);
    const controller = new AbortController();
    const timer = setTimeout(
        () => controller.abort(),
        options?.timeoutMs ?? SOURCE_CONTROL_TIMEOUT_MS,
    );
    let res: Response;
    try {
        res = await fetchImpl(
            `https://api.github.com/app/installations/${config.installationId}/access_tokens`,
            {
                method: "POST",
                headers: {
                    Accept: "application/vnd.github+json",
                    Authorization: `Bearer ${jwt}`,
                    "X-GitHub-Api-Version": "2022-11-28",
                },
                signal: controller.signal,
            },
        );
    } finally {
        clearTimeout(timer);
    }

    if (!res.ok) {
        throw new SourceControlError(
            res.status === 401 || res.status === 403 ? res.status : 502,
            "github_token_exchange_failed",
            `GitHub installation token exchange failed (HTTP ${res.status}).`,
        );
    }

    const payload: unknown = await res.json();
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
    setBoundedMap(installationTokenCache, tokenKey, entry, 8);

    if (edgeCache) {
        const ttlSec = Math.max(
            30,
            Math.floor((expiresAtMs - GITHUB_TOKEN_REFRESH_MARGIN_MS - nowMs) / 1000),
        );
        const putWork = edgeCache
            .put(
                edgeCacheRequest("install-token", tokenKey),
                new Response(JSON.stringify(entry), {
                    headers: {
                        "Content-Type": "application/json",
                        "Cache-Control": `private, max-age=${ttlSec}`,
                    },
                }),
            )
            .catch(() => undefined);
        if (options?.waitUntil) {
            options.waitUntil(putWork);
        } else {
            void putWork;
        }
    }

    return entry.token;
}

export function createSourceControlProvider(
    config: SourceControlConfig,
    options?: {
        readOnly?: boolean;
        timeoutMs?: number;
        fetchImpl?: ForgeFetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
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

export function isDependencyPullRequest(thread: Thread): boolean {
    if (thread.kind !== "pull_request") {
        return false;
    }
    const login = thread.author?.login.toLowerCase() ?? "";
    if (DEPENDENCY_BOT_LOGINS.has(login)) {
        return true;
    }
    if (thread.labels.some((label) => label.name.trim().toLowerCase() === "dependencies")) {
        return true;
    }
    if (
        (thread.author?.isBotHint === true || login.endsWith("[bot]")) &&
        /^(?:build|chore)\(deps/i.test(thread.title)
    ) {
        return true;
    }
    return false;
}

function mapThread(thread: Thread): SourceControlThreadItem {
    const parsedNum = Number.parseInt(thread.ref.number, 10);
    return {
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

function mapCiRun(run: CiRun): SourceControlCiRunItem {
    const startedMs = run.startedAt?.getTime() ?? run.createdAt?.getTime();
    const completedMs = run.completedAt?.getTime();
    const durationSeconds =
        startedMs !== undefined && completedMs !== undefined && completedMs >= startedMs
            ? Math.round((completedMs - startedMs) / 1000)
            : undefined;
    return {
        id: run.ref.id,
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

const ADVISORY_ID_PATTERN = /\b(?:GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}|CVE-\d{4}-\d{4,}|GO-\d{4}-\d{4,})\b/gi;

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

function mapSecurityAlert(alert: SecurityAlert): SourceControlSecurityAlert {
    const source = mapAlertKindToSource(alert.kind);
    return {
        id: `${source}:${alert.ref.id}`,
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

function getErrorName(err: unknown): string {
    return err instanceof Error ? err.name : "";
}

function getErrorStatus(err: unknown): number | undefined {
    if (isRecord(err) && typeof err.status === "number") {
        return err.status;
    }
    return undefined;
}

function getErrorMessage(err: unknown, fallback: string): string {
    if (err instanceof Error && err.message.trim().length > 0) {
        return err.message.trim();
    }
    return fallback;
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

export interface FetchSourceControlOptions {
    state?: SourceControlThreadState;
    refresh?: boolean;
    nowMs?: number;
    cacheOrigin?: string;
    waitUntil?: (promise: Promise<unknown>) => void;
    provider?: ForgeProvider;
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
            pull_requests: [],
            issues: [],
            dependency_prs: [],
            ci_runs: [],
            security_alerts: [],
            security_sources: [],
        };
    }

    const cacheKey = `${config.repoFullName}:${state}:${config.readOnly ? "ro" : "rw"}`;
    const edgeCache = options?.provider ? null : getEdgeCache();

    if (!options?.refresh) {
        const hit = await readSnapshotCache(cacheKey, edgeCache, nowMs);
        if (hit) {
            return { ...hit, cached: true };
        }
    }

    const provider =
        options?.provider ??
        createSourceControlProvider(config, {
            readOnly: true,
            waitUntil: options?.waitUntil,
        });
    const repoRef = makeRepoRef(provider, config.repoOwner, config.repoName);

    const cachedCommon = options?.refresh
        ? null
        : await readCommonSliceCache(config.repoFullName, edgeCache, nowMs);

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

    let commonSlice: CommonSourceControlSlice;
    let prRes: PromiseSettledResult<Page<Thread>>;
    let issueRes: PromiseSettledResult<Page<Thread>>;

    if (cachedCommon) {
        [prRes, issueRes] = await Promise.allSettled([prPromise, issuePromise]);
        commonSlice = cachedCommon;
    } else {
        const [settledPr, settledIssue, repoRes, ciRes, ...alertResults] = await Promise.allSettled([
            prPromise,
            issuePromise,
            provider.repos.get(repoRef),
            provider.ci.runs(repoRef, { perPage: 15 }).page(),
            ...SECURITY_ALERT_KINDS.map((kind) =>
                provider.securityAlerts.list(repoRef, { kind, state: "open", perPage: 30 }).page(),
            ),
        ]);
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
            commonErrors.push(`repo: ${getErrorMessage(repoRes.reason, "failed to load repository")}`);
        }

        let ciRateLimit: SourceControlRateLimit | undefined;
        let ciOk = false;
        const ciRuns: SourceControlCiRunItem[] = [];
        if (ciRes.status === "fulfilled") {
            ciOk = true;
            ciRateLimit = mapRateLimit(ciRes.value.rateLimit);
            for (const run of ciRes.value.items) {
                ciRuns.push(mapCiRun(run));
            }
        } else if (!isUnavailableAlertError(ciRes.reason)) {
            commonErrors.push(`ci: ${getErrorMessage(ciRes.reason, "failed to load CI runs")}`);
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
                const mapped = settled.value.items.map(mapSecurityAlert);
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
                securitySources.push({
                    source,
                    status: "error",
                    detail: getErrorMessage(settled.reason, "failed to query alerts"),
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
            writeCommonSliceCache(
                config.repoFullName,
                edgeCache,
                commonSlice,
                nowMs,
                options?.waitUntil,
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
            pullRequests.push(mapThread(item));
        }
    } else {
        errors.push(`pulls: ${getErrorMessage(prRes.reason, "failed to load pull requests")}`);
    }

    let issuePage: Page<Thread> | null = null;
    const issues: SourceControlThreadItem[] = [];
    if (issueRes.status === "fulfilled") {
        successCount++;
        issuePage = issueRes.value;
        for (const item of issueRes.value.items) {
            if (item.kind === "issue") {
                issues.push(mapThread(item));
            }
        }
    } else {
        errors.push(`issues: ${getErrorMessage(issueRes.reason, "failed to load issues")}`);
    }

    const dependencyPrs = pullRequests.filter((pr) => pr.is_dependency_pr);
    const available = successCount > 0;
    const snapshot: SourceControlSnapshot = {
        configured: true,
        available,
        can_write: !config.readOnly,
        fetched_at: fetchedAt,
        cached: false,
        error: errors.length > 0 ? errors.join(" · ") : undefined,
        state,
        repo: commonSlice.repo,
        rate_limit: pickLatestRateLimit([prPage, issuePage]) ?? commonSlice.ci_rate_limit,
        pull_requests: pullRequests,
        issues,
        dependency_prs: dependencyPrs,
        ci_runs: commonSlice.ci_runs,
        security_alerts: commonSlice.security_alerts,
        security_sources: commonSlice.security_sources,
    };

    if (available) {
        writeSnapshotCache(cacheKey, edgeCache, snapshot, nowMs, options?.waitUntil);
    }

    return snapshot;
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
    options?: { provider?: ForgeProvider },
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

        invalidateSourceControlSnapshotCache(config.repoFullName);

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
        if (name === "ReadOnlyError" || name === "ForbiddenError" || name === "InsufficientScopeError") {
            throw new SourceControlError(
                403,
                "github_issue_forbidden",
                "GitHub App does not have permission to create issues on this repository.",
            );
        }
        throw new SourceControlError(
            502,
            "github_issue_create_failed",
            getErrorMessage(err, "Failed to create GitHub issue."),
        );
    }
}
