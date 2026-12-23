import type { OverviewEnvelope } from "../../shared/types/dashboard";
import type {
    AdminDailyActivityResponse,
    AdminFeedbackListResponse,
    AdminFeedbackUpdateResponse,
    AdminGuildsResponse,
    AdminOwnersResponse,
    AdminOverviewResponse,
    AdminTimeSeriesResponse,
    AdminUptimeResponse,
    FeedbackFilter,
    FeedbackStatus,
    HealthResponse,
    TimeRange,
    UptimeWindow,
} from "../../shared/types/voicett";
import { type EnvRecord, isRecord, readEnvString, readOidcBinding } from "./env";

const DEFAULT_TIMEOUT_MS = 6000;
const OIDC_EXPIRY_BUFFER_MS = 60_000;
const VOICETT_READ_CACHE_TTL_MS = 10_000;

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
}

const oidcTokenCache = new Map<string, CachedTokenEntry>();
const inFlightOidcToken = new Map<string, Promise<string>>();
const readCache = new Map<string, ReadCacheEntry>();
const inFlightReads = new Map<string, Promise<unknown>>();

export function resetVoicettCacheForTest(): void {
    oidcTokenCache.clear();
    inFlightOidcToken.clear();
    readCache.clear();
    inFlightReads.clear();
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
 * Reuses cached JWTs until 60s before `exp` and coalesces concurrent mints.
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
            const pending = inFlightOidcToken.get(key);
            if (pending) {
                return pending;
            }
        }

        const audience = readEnvString(env, "OIDC_AUDIENCE");
        const mintPromise = (async () => {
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
            }
            return trimmed;
        })();

        inFlightOidcToken.set(key, mintPromise);
        try {
            return await mintPromise;
        } finally {
            if (inFlightOidcToken.get(key) === mintPromise) {
                inFlightOidcToken.delete(key);
            }
        }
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

async function fetchWithTimeout(
    fetchImpl: FetchLike,
    url: string,
    init: RequestInit,
    timeoutMs: number,
): Promise<Response> {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), timeoutMs);
    try {
        return await fetchImpl(url, { ...init, signal: controller.signal });
    } finally {
        clearTimeout(timer);
    }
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
    },
): Promise<{ data: T; latencyMs: number }> {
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

    const execute = async (forceRefreshToken: boolean): Promise<{ data: T; latencyMs: number }> => {
        const headers: Record<string, string> = {
            Accept: "application/json",
        };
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
        let res: Response;
        try {
            res = await fetchWithTimeout(
                fetchImpl,
                url,
                { method, headers, body: bodyStr },
                timeoutMs,
            );
        } catch (err) {
            const message = err instanceof Error ? err.message : "network error";
            throw new VoicettApiError(
                502,
                "upstream_unreachable",
                `voicett unreachable: ${message}`,
            );
        }

        const latencyMs = Math.max(0, Date.now() - started);
        if (!res.ok) {
            throw new VoicettApiError(
                res.status,
                "upstream_http_error",
                `voicett returned HTTP ${res.status}`,
            );
        }

        const data = (await res.json()) as T;
        return { data, latencyMs };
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
    fetcher: () => Promise<T>,
    shouldCache: (val: T) => boolean = () => true,
): Promise<T> {
    const baseUrl = readEnvString(env, "VOICETT_API_BASE_URL") ?? "";
    const fullKey = `${baseUrl}|${cacheKey}`;
    const nowMs = Date.now();

    if (!opts.refresh) {
        const hit = readCache.get(fullKey);
        if (hit && hit.expiresAtMs > nowMs) {
            return hit.value as T;
        }
        const pending = inFlightReads.get(fullKey);
        if (pending) {
            return pending as Promise<T>;
        }
    }

    const work = fetcher().then((val) => {
        if (shouldCache(val)) {
            readCache.set(fullKey, {
                value: val,
                expiresAtMs: Date.now() + VOICETT_READ_CACHE_TTL_MS,
            });
        }
        return val;
    });

    inFlightReads.set(fullKey, work);
    try {
        return await work;
    } finally {
        if (inFlightReads.get(fullKey) === work) {
            inFlightReads.delete(fullKey);
        }
    }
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
): Promise<{ health: HealthResponse; latencyMs: number }> {
    const { data, latencyMs } = await requestVoicettJson<HealthResponse>(env, "/health", {
        authenticated: false,
        timeoutMs: 4000,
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
        async () => {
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
                    },
                );
                return {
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
                };
            } catch (err) {
                const isUnreachable =
                    err instanceof VoicettApiError && err.code === "upstream_unreachable";
                const healthProbe = isUnreachable
                    ? null
                    : await fetchVoicettHealth(env, opts.fetchImpl).catch(() => null);
                const message =
                    err instanceof VoicettApiError
                        ? `${err.code} (${err.status})`
                        : err instanceof Error
                          ? err.message
                          : "unknown error";
                return {
                    online: healthProbe !== null,
                    latency_ms: healthProbe?.latencyMs ?? Math.max(0, Date.now() - started),
                    checked_at: checkedAt,
                    error: message,
                    health: healthProbe?.health ?? null,
                    overview: null,
                };
            }
        },
        (res) => res.online && res.overview !== null,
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
    return cachedRead(env, `timeseries:${range}`, opts, async () => {
        const { data } = await requestVoicettJson<AdminTimeSeriesResponse>(
            env,
            `/v1/admin/timeseries?range=${encodeURIComponent(range)}`,
            {
                authenticated: true,
                fetchImpl: opts.fetchImpl,
                token: opts.token,
            },
        );
        return data;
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
    return cachedRead(env, `guilds:${range}:${clamped}`, opts, async () => {
        const { data } = await requestVoicettJson<AdminGuildsResponse>(
            env,
            `/v1/admin/guilds?range=${encodeURIComponent(range)}&limit=${clamped}`,
            {
                authenticated: true,
                fetchImpl: opts.fetchImpl,
                token: opts.token,
            },
        );
        return data;
    });
}

export async function fetchVoicettUptime(
    env: EnvRecord,
    window: UptimeWindow = "72h",
    opts?: VoicettRequestOptions,
): Promise<AdminUptimeResponse> {
    const resolved = opts ?? {};
    return cachedRead(env, `uptime:${window}`, resolved, async () => {
        const { data } = await requestVoicettJson<AdminUptimeResponse>(
            env,
            `/v1/admin/uptime?window=${encodeURIComponent(window)}`,
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
            },
        );
        return data;
    });
}

export async function fetchVoicettDailyActivity(
    env: EnvRecord,
    days = 365,
    opts?: VoicettRequestOptions,
): Promise<AdminDailyActivityResponse> {
    const resolved = opts ?? {};
    const clamped = Math.max(30, Math.min(365, Math.trunc(days)));
    return cachedRead(env, `activity:${clamped}`, resolved, async () => {
        const { data } = await requestVoicettJson<AdminDailyActivityResponse>(
            env,
            `/v1/admin/activity?days=${clamped}`,
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
            },
        );
        return data;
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
    return cachedRead(env, `feedback:${status}:${clamped}`, resolved, async () => {
        const { data } = await requestVoicettJson<AdminFeedbackListResponse>(
            env,
            `/v1/admin/feedback?status=${encodeURIComponent(status)}&limit=${clamped}`,
            {
                authenticated: true,
                fetchImpl: resolved.fetchImpl,
                token: resolved.token,
            },
        );
        return data;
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
