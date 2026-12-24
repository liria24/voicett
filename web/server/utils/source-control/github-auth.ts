import type { FetchLike as ForgeFetchLike, ForgeProvider, RepoRef } from "forges";
import { github } from "forges/github";
import {
    edgeCacheRequest,
    getEdgeCache,
    setBoundedMapEntry,
    writeEdgeJsonCache,
} from "../edge-cache";
import { isRecord } from "../env";
import { fetchJsonWithTimeout } from "../http-client";
import {
    createGitHubUserAgentFetch,
    type RepoSlug,
    SOURCE_CONTROL_CACHE_PREFIX,
    SOURCE_CONTROL_TIMEOUT_MS,
    type SourceControlConfig,
    SourceControlError,
} from "./config";

const GITHUB_JWT_LIFETIME_SECONDS = 480;
const GITHUB_TOKEN_REFRESH_MARGIN_MS = 60_000;
const INSTALLATION_ID_CACHE_TTL_MS = 6 * 60 * 60 * 1000;
const MAX_AUTH_CACHE_ENTRIES = 64;

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

interface CachedInstallationToken {
    token: string;
    expiresAtMs: number;
}

const installationIdCache = new Map<string, MemoryCacheEntry<number>>();
const installationTokenCache = new Map<string, CachedInstallationToken>();
const rsaSigningKeyCache = new Map<string, CryptoKey>();

export function clearGitHubAuthCaches(): void {
    installationIdCache.clear();
    installationTokenCache.clear();
    rsaSigningKeyCache.clear();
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
    setBoundedMapEntry(rsaSigningKeyCache, privateKeyPem, key, 4);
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

/**
 * Resolves the GitHub App installation ID for a given repository owner.
 * Uses `FORGES_GITHUB_INSTALLATION_ID` directly for the primary owner and resolves other
 * owners (e.g. `liry24`) via `GET /repos/{owner}/{repo}/installation` with 6h public caching.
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
    setBoundedMapEntry(
        installationIdCache,
        cacheKey,
        { value: payload.id, expiresAt },
        MAX_AUTH_CACHE_ENTRIES,
    );

    writeEdgeJsonCache(
        edgeCache,
        edgeReq,
        { id: payload.id, expiresAt },
        Math.floor(INSTALLATION_ID_CACHE_TTL_MS / 1000),
        options?.waitUntil,
    );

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
    setBoundedMapEntry(installationTokenCache, tokenKey, entry, 16);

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
