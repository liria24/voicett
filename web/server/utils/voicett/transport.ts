import { setBoundedMapEntry } from "../edge-cache";
import { readEnvString } from "../env";
import type { EnvRecord } from "../env";
import { cancelResponseBody, fetchWithTimeout } from "../http-client";
import {
    acquireVoicettAuthToken,
    clearVoicettAuthCache,
    hasCachedOidcToken,
    invalidateCachedOidcToken,
    VoicettApiError,
} from "./auth";

const DEFAULT_TIMEOUT_MS = 6000;
export const VOICETT_READ_CACHE_TTL_MS = 10_000;
export const VOICETT_NEGATIVE_CACHE_TTL_MS = 4_000;
const MAX_READ_CACHE_ENTRIES = 128;

export interface FetchLike {
    (input: RequestInfo | URL, init?: RequestInit): Promise<Response>;
}

export interface VoicettRequestOptions {
    fetchImpl?: FetchLike;
    token?: string;
    refresh?: boolean;
}

interface ReadCacheEntry {
    value: unknown;
    expiresAtMs: number;
    etag?: string;
}

export interface RequestVoicettResult<T> {
    data: T;
    latencyMs: number;
    etag?: string;
    notModified: boolean;
}

const readCache = new Map<string, ReadCacheEntry>();

function normalizeBaseUrl(raw: string): string {
    return raw.trim().replace(/\/+$/, "");
}

export function resetVoicettCacheForTest(): void {
    clearVoicettAuthCache();
    readCache.clear();
}

export async function requestVoicettJson<T>(
    env: EnvRecord,
    path: string,
    options?: {
        method?: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
        body?: unknown;
        authenticated?: boolean;
        timeoutMs?: number;
        fetchImpl?: FetchLike;
        token?: string;
        ifNoneMatch?: string;
        cachedValue?: T;
    },
): Promise<RequestVoicettResult<T>> {
    const baseUrl = readEnvString(env, "VOICETT_API_BASE_URL");
    if (!baseUrl) {
        throw new VoicettApiError(
            503,
            "voicett_url_missing",
            "VOICETT_API_BASE_URL is not configured",
        );
    }

    const fetchImpl = options?.fetchImpl ?? fetch;
    const timeoutMs = options?.timeoutMs ?? DEFAULT_TIMEOUT_MS;
    const url = `${normalizeBaseUrl(baseUrl)}${path}`;
    const method = options?.method ?? "GET";
    const authenticated = options?.authenticated !== false;

    const execute = async (forceRefreshToken: boolean): Promise<RequestVoicettResult<T>> => {
        const headers: Record<string, string> = {
            Accept: "application/json",
        };
        if (method === "GET" && options?.ifNoneMatch) {
            headers["If-None-Match"] = options.ifNoneMatch;
        }
        if (authenticated) {
            const token =
                !forceRefreshToken && options?.token
                    ? options.token
                    : await acquireVoicettAuthToken(env, { forceRefresh: forceRefreshToken });
            headers.Authorization = `Bearer ${token}`;
        }

        let bodyStr: string | undefined;
        if (options?.body !== undefined) {
            headers["Content-Type"] = "application/json";
            bodyStr = JSON.stringify(options.body);
        }

        const started = Date.now();
        try {
            return await fetchWithTimeout(
                fetchImpl,
                url,
                { method, headers, body: bodyStr },
                timeoutMs,
                async (res, signal) => {
                    const latencyMs = Math.max(0, Date.now() - started);
                    const etag = res.headers.get("etag") ?? undefined;
                    if (res.status === 304 && options?.cachedValue !== undefined) {
                        await cancelResponseBody(res);
                        return {
                            data: options.cachedValue,
                            latencyMs,
                            etag: etag ?? options.ifNoneMatch,
                            notModified: true,
                        };
                    }
                    if (!res.ok) {
                        await cancelResponseBody(res);
                        throw new VoicettApiError(
                            res.status,
                            "upstream_http_error",
                            `voicett returned HTTP ${res.status}`,
                        );
                    }

                    try {
                        const data = (await res.json()) as T;
                        return { data, latencyMs, etag, notModified: false };
                    } catch (err) {
                        if (signal.aborted) {
                            throw new VoicettApiError(
                                502,
                                "upstream_unreachable",
                                "voicett response body timed out",
                            );
                        }
                        const message = err instanceof Error ? err.message : "invalid json";
                        throw new VoicettApiError(
                            502,
                            "upstream_invalid_response",
                            `voicett returned invalid JSON: ${message}`,
                        );
                    }
                },
            );
        } catch (err) {
            if (err instanceof VoicettApiError) {
                throw err;
            }
            const message = err instanceof Error ? err.message : "network error";
            throw new VoicettApiError(
                502,
                "upstream_unreachable",
                `voicett unreachable: ${message}`,
            );
        }
    };

    try {
        return await execute(false);
    } catch (err) {
        // Retry once with a freshly minted OIDC token if a cached JWT expired or rotated.
        if (
            authenticated &&
            !options?.token &&
            err instanceof VoicettApiError &&
            err.status === 401 &&
            hasCachedOidcToken(env)
        ) {
            invalidateCachedOidcToken(env);
            return execute(true);
        }
        throw err;
    }
}

export async function cachedVoicettRead<T>(
    env: EnvRecord,
    cacheKey: string,
    opts: VoicettRequestOptions,
    fetcher: (previous?: { value: T; etag?: string }) => Promise<{ value: T; etag?: string }>,
    ttlResolver: (val: T) => number = () => VOICETT_READ_CACHE_TTL_MS,
): Promise<T> {
    const baseUrl = readEnvString(env, "VOICETT_API_BASE_URL") ?? "";
    const fullKey = `${baseUrl}|${cacheKey}`;
    const nowMs = Date.now();
    const hit = readCache.get(fullKey);

    if (!opts.refresh && hit && hit.expiresAtMs > nowMs) {
        return hit.value as T;
    }

    const previous = hit && hit.etag ? { value: hit.value as T, etag: hit.etag } : undefined;
    const fetched = await fetcher(previous);
    const ttlMs = ttlResolver(fetched.value);
    if (ttlMs > 0) {
        const storedAt = Date.now();
        setBoundedMapEntry(
            readCache,
            fullKey,
            {
                value: fetched.value,
                expiresAtMs: storedAt + ttlMs,
                etag: fetched.etag,
            },
            MAX_READ_CACHE_ENTRIES,
            {
                nowMs: storedAt,
                getExpiresAt: (entry) => entry.expiresAtMs,
            },
        );
    }
    return fetched.value;
}

export function invalidateVoicettReadPrefix(env: EnvRecord, prefix: string): void {
    const baseUrl = readEnvString(env, "VOICETT_API_BASE_URL") ?? "";
    const target = `${baseUrl}|${prefix}`;
    for (const key of readCache.keys()) {
        if (key.startsWith(target)) {
            readCache.delete(key);
        }
    }
}
