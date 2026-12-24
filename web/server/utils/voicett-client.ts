import type { OverviewEnvelope } from "../../shared/types/dashboard";
import type { GoAdminSecurityResponse } from "../../shared/types/security";
import type {
    AdminDailyActivityResponse,
    AdminFeedbackListResponse,
    AdminFeedbackUpdateResponse,
    AdminGuildsResponse,
    AdminOwnersResponse,
    AdminOverviewResponse,
    AdminTimeSeriesResponse,
    FeedbackFilter,
    FeedbackStatus,
    HealthResponse,
    TimeRange,
    UptimeWindow,
} from "../../shared/types/voicett";
import { type EnvRecord, isRecord, readEnvString, readOidcBinding } from "./env";

const DEFAULT_TIMEOUT_MS = 6000;
const FALLBACK_HEALTH_TIMEOUT_MS = 1500;
const OIDC_EXPIRY_BUFFER_MS = 60_000;
const OIDC_FALLBACK_CACHE_TTL_MS = 60_000;
const VOICETT_READ_CACHE_TTL_MS = 10_000;
const VOICETT_NEGATIVE_CACHE_TTL_MS = 4_000;
const MAX_READ_CACHE_ENTRIES = 128;

export class VoicettApiError extends Error {
    readonly status: number;
    readonly code: string;

    constructor(status: number, code: string, message: string) {
        super(message);
        this.name = "VoicettApiError";
        this.status = status;
        this.code = code;
    }
}

export interface FetchLike {
    (input: RequestInfo | URL, init?: RequestInit): Promise<Response>;
}

export interface VoicettRequestOptions {
    fetchImpl?: FetchLike;
    token?: string;
    refresh?: boolean;
}

interface CachedTokenEntry {
    token: string;
    expiresAtMs: number;
}

interface ReadCacheEntry {
    value: unknown;
    expiresAtMs: number;
    etag?: string;
}

const oidcTokenCache = new Map<string, CachedTokenEntry>();
const readCache = new Map<string, ReadCacheEntry>();

function setBoundedReadCache(key: string, entry: ReadCacheEntry, nowMs: number): void {
    readCache.delete(key);
    readCache.set(key, entry);
    if (readCache.size <= MAX_READ_CACHE_ENTRIES) {
        return;
    }
    for (const [candidateKey, candidate] of readCache) {
        if (candidate.expiresAtMs <= nowMs) {
            readCache.delete(candidateKey);
        }
    }
    while (readCache.size > MAX_READ_CACHE_ENTRIES) {
        const oldest = readCache.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        readCache.delete(oldest);
    }
}

export function resetVoicettCacheForTest(): void {
    oidcTokenCache.clear();
    readCache.clear();
}

function normalizeBaseUrl(raw: string): string {
    return raw.trim().replace(/\/+$/, "");
}

function isProductionEnv(env: EnvRecord): boolean {
    const nodeEnv = readEnvString(env, "NODE_ENV");
    if (nodeEnv === "development" || nodeEnv === "test") {
        return false;
    }
    return true;
}

function parseJwtExpiryMs(token: string): number | null {
    const parts = token.split(".");
    if (parts.length !== 3) {
        return null;
    }
    const payloadPart = parts[1];
    if (!payloadPart) {
        return null;
    }
    try {
        const padded = payloadPart
            .replace(/-/g, "+")
            .replace(/_/g, "/")
            .padEnd(Math.ceil(payloadPart.length / 4) * 4, "=");
        const decoded: unknown = JSON.parse(atob(padded));
        if (isRecord(decoded) && typeof decoded.exp === "number" && Number.isFinite(decoded.exp)) {
            return decoded.exp * 1000;
        }
    } catch {
        // Non-JWT or non-JSON payload.
    }
    return null;
}

function oidcCacheKey(env: EnvRecord): string {
    return readEnvString(env, "OIDC_AUDIENCE") ?? "__default__";
}

function invalidateCachedOidcToken(env: EnvRecord): void {
    oidcTokenCache.delete(oidcCacheKey(env));
}

/**
 * Acquires a short-lived Cloudflare Workers OIDC JWT from the VOICETT_OIDC binding.
 * Reuses resolved JWT strings until 60s before `exp` (no cross-request Promise sharing).
 * Never falls back to static tokens in production.
 */
export async function acquireVoicettAuthToken(
    env: EnvRecord,
    options?: { forceRefresh?: boolean; nowMs?: number },
): Promise<string> {
    const nowMs = options?.nowMs ?? Date.now();
    const binding = readOidcBinding(env, "VOICETT_OIDC");
    if (binding) {
        const key = oidcCacheKey(env);
        if (!options?.forceRefresh) {
            const cached = oidcTokenCache.get(key);
            if (cached && cached.expiresAtMs > nowMs) {
                return cached.token;
            }
        }

        const audience = readEnvString(env, "OIDC_AUDIENCE");
        const raw = audience
            ? await binding.getToken({ aud: audience })
            : await binding.getToken();
        const token = typeof raw === "string" ? raw : raw.token;
        if (!token || token.trim().length === 0) {
            throw new VoicettApiError(
                503,
                "oidc_empty_token",
                "OIDC token binding returned empty token",
            );
        }
        const trimmed = token.trim();
        const expMs = parseJwtExpiryMs(trimmed);
        if (expMs !== null && expMs - OIDC_EXPIRY_BUFFER_MS > nowMs) {
            oidcTokenCache.set(key, {
                token: trimmed,
                expiresAtMs: expMs - OIDC_EXPIRY_BUFFER_MS,
            });
        } else if (expMs === null) {
            oidcTokenCache.set(key, {
                token: trimmed,
                expiresAtMs: nowMs + OIDC_FALLBACK_CACHE_TTL_MS,
            });
        }
        return trimmed;
    }

    if (!isProductionEnv(env)) {
        const devToken = readEnvString(env, "DEV_LOCAL_BEARER_TOKEN");
        if (devToken) {
            return devToken;
        }
    }

    throw new VoicettApiError(
        503,
        "oidc_binding_unavailable",
        "VOICETT_OIDC binding is not available in this runtime",
    );
}

interface RequestVoicettResult<T> {
    data: T;
    latencyMs: number;
    etag?: string;
    notModified: boolean;
}

async function cancelResponseBody(res: Response): Promise<void> {
    await res.body?.cancel().catch(() => undefined);
}

async function requestVoicettJson<T>(
    env: EnvRecord,
    path: string,
    options?: {
        method?: "GET" | "PATCH";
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
        const controller = new AbortController();
        const timer = setTimeout(() => controller.abort(), timeoutMs);
        try {
            let res: Response;
            try {
                res = await fetchImpl(url, {
                    method,
                    headers,
                    body: bodyStr,
                    signal: controller.signal,
                });
            } catch (err) {
                const message = err instanceof Error ? err.message : "network error";
                throw new VoicettApiError(
                    502,
                    "upstream_unreachable",
                    `voicett unreachable: ${message}`,
                );
            }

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
                if (controller.signal.aborted) {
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
        } finally {
            clearTimeout(timer);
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
            oidcTokenCache.has(oidcCacheKey(env))
        ) {
            invalidateCachedOidcToken(env);
            return execute(true);
        }
        throw err;
    }
}

async function cachedRead<T>(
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

    const previous =
        hit && hit.etag
            ? { value: hit.value as T, etag: hit.etag }
            : undefined;
    const fetched = await fetcher(previous);
    const ttlMs = ttlResolver(fetched.value);
    if (ttlMs > 0) {
        const storedAt = Date.now();
        setBoundedReadCache(
            fullKey,
            {
                value: fetched.value,
                expiresAtMs: storedAt + ttlMs,
                etag: fetched.etag,
            },
            storedAt,
        );
    }
    return fetched.value;
}

function invalidateReadPrefix(env: EnvRecord, prefix: string): void {
    const baseUrl = readEnvString(env, "VOICETT_API_BASE_URL") ?? "";
    const target = `${baseUrl}|${prefix}`;
    for (const key of readCache.keys()) {
        if (key.startsWith(target)) {
            readCache.delete(key);
        }
    }
}

export async function fetchVoicettHealth(
    env: EnvRecord,
    fetchImpl?: FetchLike,
    timeoutMs = 4000,
): Promise<{ health: HealthResponse; latencyMs: number }> {
    const { data, latencyMs } = await requestVoicettJson<HealthResponse>(env, "/health", {
        authenticated: false,
        timeoutMs,
        fetchImpl,
    });
    return { health: data, latencyMs };
}

export async function fetchVoicettOwners(
    env: EnvRecord,
    fetchImpl?: FetchLike,
    token?: string,
): Promise<AdminOwnersResponse> {
    const { data } = await requestVoicettJson<AdminOwnersResponse>(env, "/v1/admin/owners", {
        authenticated: true,
        timeoutMs: 4000,
        fetchImpl,
        token,
    });
    return data;
}

export async function fetchVoicettOverviewEnvelope(
    env: EnvRecord,
    fetchImplOrOpts?: FetchLike | VoicettRequestOptions,
): Promise<OverviewEnvelope> {
    const opts: VoicettRequestOptions =
        typeof fetchImplOrOpts === "function"
            ? { fetchImpl: fetchImplOrOpts }
            : (fetchImplOrOpts ?? {});

    return cachedRead(
        env,
        "overview",
        opts,
        async (previous) => {
            const checkedAt = new Date().toISOString();
            const started = Date.now();
            try {
                const overviewRes = await requestVoicettJson<AdminOverviewResponse>(
                    env,
                    "/v1/admin/overview",
                    {
                        authenticated: true,
                        fetchImpl: opts.fetchImpl,
                        token: opts.token,
                        ifNoneMatch: previous?.value.overview ? previous.etag : undefined,
                        cachedValue: previous?.value.overview ?? undefined,
                    },
                );
                return {
                    value: {
                        online: true,
                        latency_ms: overviewRes.latencyMs,
                        checked_at: checkedAt,
                        health: {
                            status: "ok",
                            modules: {
                                http: true,
                                voicett: overviewRes.data.discord_connected,
                            },
                        },
                        overview: overviewRes.data,
                    },
                    etag: overviewRes.etag,
                };
            } catch (err) {
                console.warn("[voicett-client] overview request failed", err);
                const isUnreachable =
                    err instanceof VoicettApiError && err.code === "upstream_unreachable";
                const healthProbe = isUnreachable
                    ? null
                    : await fetchVoicettHealth(
                          env,
                          opts.fetchImpl,
                          FALLBACK_HEALTH_TIMEOUT_MS,
                      ).catch(() => null);
                let message = "Unable to fetch bot overview.";
                if (err instanceof VoicettApiError) {
                    if (err.code === "upstream_unreachable") {
                        message = "Bot API is currently unreachable.";
                    } else if (err.code === "upstream_http_error") {
                        message = `Bot API returned HTTP ${err.status}.`;
                    } else if (err.code === "upstream_invalid_response") {
                        message = "Bot API returned an invalid response.";
                    } else {
                        message = `Bot API unavailable (HTTP ${err.status}).`;
                    }
                }
                return {
                    value: {
                        online: healthProbe !== null,
                        latency_ms: healthProbe?.latencyMs ?? Math.max(0, Date.now() - started),
                        checked_at: checkedAt,
                        error: message,
                        health: healthProbe?.health ?? null,
                        overview: null,
                    },
                };
            }
        },
        (res) =>
            res.online && res.overview !== null
                ? VOICETT_READ_CACHE_TTL_MS
                : VOICETT_NEGATIVE_CACHE_TTL_MS,
    );
}

export async function fetchVoicettTimeSeries(
    env: EnvRecord,
    range: TimeRange,
    fetchImplOrOpts?: FetchLike | VoicettRequestOptions,
): Promise<AdminTimeSeriesResponse> {
    const opts: VoicettRequestOptions =
        typeof fetchImplOrOpts === "function"
            ? { fetchImpl: fetchImplOrOpts }
            : (fetchImplOrOpts ?? {});
    return cachedRead(env, `timeseries:${range}`, opts, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminTimeSeriesResponse>(
            env,
            `/v1/admin/timeseries?range=${encodeURIComponent(range)}`,
            {
                authenticated: true,
                fetchImpl: opts.fetchImpl,
                token: opts.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function fetchVoicettGuilds(
    env: EnvRecord,
    range: TimeRange,
    limit = 50,
    fetchImplOrOpts?: FetchLike | VoicettRequestOptions,
): Promise<AdminGuildsResponse> {
    const opts: VoicettRequestOptions =
        typeof fetchImplOrOpts === "function"
            ? { fetchImpl: fetchImplOrOpts }
            : (fetchImplOrOpts ?? {});
    const clamped = Math.max(1, Math.min(200, Math.trunc(limit)));
    return cachedRead(env, `guilds:${range}:${clamped}`, opts, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminGuildsResponse>(
            env,
            `/v1/admin/guilds?range=${encodeURIComponent(range)}&limit=${clamped}`,
            {
                authenticated: true,
                fetchImpl: opts.fetchImpl,
                token: opts.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function fetchVoicettDailyActivity(
    env: EnvRecord,
    days = 365,
    opts?: VoicettRequestOptions,
): Promise<AdminDailyActivityResponse> {
    const resolved = opts ?? {};
    const clamped = Math.max(30, Math.min(365, Math.trunc(days)));
    return cachedRead(env, `activity:${clamped}`, resolved, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminDailyActivityResponse>(
            env,
            `/v1/admin/activity?days=${clamped}`,
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function fetchVoicettFeedback(
    env: EnvRecord,
    status: FeedbackFilter = "open",
    limit = 100,
    opts?: VoicettRequestOptions,
): Promise<AdminFeedbackListResponse> {
    const resolved = opts ?? {};
    const clamped = Math.max(1, Math.min(200, Math.trunc(limit)));
    return cachedRead(env, `feedback:${status}:${clamped}`, resolved, async (previous) => {
        const { data, etag } = await requestVoicettJson<AdminFeedbackListResponse>(
            env,
            `/v1/admin/feedback?status=${encodeURIComponent(status)}&limit=${clamped}`,
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export async function updateVoicettFeedbackStatus(
    env: EnvRecord,
    id: number,
    status: FeedbackStatus,
    opts?: VoicettRequestOptions,
): Promise<AdminFeedbackUpdateResponse> {
    const safeId = Math.trunc(id);
    if (!Number.isSafeInteger(safeId) || safeId <= 0) {
        throw new VoicettApiError(400, "invalid_id", "Feedback id must be a positive integer");
    }
    const { data } = await requestVoicettJson<AdminFeedbackUpdateResponse>(
        env,
        `/v1/admin/feedback/${safeId}`,
        {
            method: "PATCH",
            body: { status },
            authenticated: true,
            fetchImpl: opts?.fetchImpl,
            token: opts?.token,
        },
    );
    invalidateReadPrefix(env, "feedback:");
    return data;
}

export async function fetchVoicettSecurity(
    env: EnvRecord,
    opts?: VoicettRequestOptions,
): Promise<GoAdminSecurityResponse> {
    const resolved = opts ?? {};
    return cachedRead(env, "security", resolved, async (previous) => {
        const { data, etag } = await requestVoicettJson<GoAdminSecurityResponse>(
            env,
            "/v1/admin/security",
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
                ifNoneMatch: previous?.etag,
                cachedValue: previous?.value,
            },
        );
        return { value: data, etag };
    });
}

export function normalizeTimeRange(raw: string | undefined): TimeRange {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "7d":
            return "7d";
        case "30d":
            return "30d";
        default:
            return "24h";
    }
}

export function normalizeUptimeWindow(raw: string | undefined): UptimeWindow {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "30d":
            return "30d";
        case "90d":
            return "90d";
        default:
            return "72h";
    }
}

export function normalizeFeedbackFilter(raw: string | undefined): FeedbackFilter {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "open":
            return "open";
        case "resolved":
            return "resolved";
        default:
            return "all";
    }
}
