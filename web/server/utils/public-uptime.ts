import type {
    AdminUptimeResponse,
    PublicServiceStatus,
    PublicUptimeResponse,
    UptimeWindow,
} from "../../shared/types/voicett";
import { type EnvRecord, readEnvString } from "./env";
import { type FetchLike, fetchVoicettHealth, fetchVoicettUptime } from "./voicett-client";

export const PUBLIC_UPTIME_FRESH_TTL_MS = 60_000;
export const PUBLIC_UPTIME_OUTAGE_TTL_MS = 15_000;
const PUBLIC_UPTIME_FALLBACK_TTL_SECONDS = 86_400;

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

const responseMemoryCache = new Map<string, MemoryCacheEntry<PublicUptimeResponse>>();
const fallbackUptimeCache = new Map<string, AdminUptimeResponse>();
const inFlightPublicUptime = new Map<string, Promise<PublicUptimeResponse>>();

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

const DEFAULT_CACHE_ORIGIN = "https://voicett.liria.me";

function edgeCacheRequest(kind: "fresh" | "fallback", key: string, origin: string): Request {
    return new Request(
        `${origin}/__internal-cache/public-uptime-v1/${kind}/${encodeURIComponent(key)}`,
    );
}

function sanitizeUptime(raw: AdminUptimeResponse): AdminUptimeResponse {
    return {
        timestamp: raw.timestamp,
        window: raw.window,
        overall_pct: raw.overall_pct,
        has_data: raw.has_data,
        ...(raw.tracked_since ? { tracked_since: raw.tracked_since } : {}),
        total_downtime_minutes: raw.total_downtime_minutes,
        buckets: raw.buckets.map((b) => ({
            start_unix: b.start_unix,
            end_unix: b.end_unix,
            label: b.label,
            status: b.status,
            uptime_pct: b.uptime_pct,
            online_minutes: b.online_minutes,
            expected_minutes: b.expected_minutes,
            downtime_minutes: b.downtime_minutes,
        })),
    };
}

function ttlForStatus(status: PublicServiceStatus): number {
    return status === "outage" ? PUBLIC_UPTIME_OUTAGE_TTL_MS : PUBLIC_UPTIME_FRESH_TTL_MS;
}

async function readFreshCache(
    edgeCache: Cache | null,
    cacheKey: string,
    cacheOrigin: string,
    nowMs: number,
): Promise<PublicUptimeResponse | null> {
    const mem = responseMemoryCache.get(cacheKey);
    if (mem && mem.expiresAt > nowMs) {
        return mem.value;
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(
                edgeCacheRequest("fresh", cacheKey, cacheOrigin),
            );
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as PublicUptimeResponse;
                const checkedMs = Date.parse(parsed.checked_at);
                const expiresAt = Number.isFinite(checkedMs)
                    ? checkedMs + ttlForStatus(parsed.status)
                    : nowMs + PUBLIC_UPTIME_FRESH_TTL_MS;
                if (expiresAt > nowMs) {
                    responseMemoryCache.set(cacheKey, { value: parsed, expiresAt });
                    if (parsed.uptime) {
                        fallbackUptimeCache.set(cacheKey, parsed.uptime);
                    }
                    return parsed;
                }
            }
        } catch {
            // Fall through to live fetch on edge cache errors.
        }
    }
    return null;
}

async function readFallbackUptime(
    edgeCache: Cache | null,
    cacheKey: string,
    cacheOrigin: string,
): Promise<AdminUptimeResponse | null> {
    const mem = fallbackUptimeCache.get(cacheKey);
    if (mem) {
        return mem;
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(
                edgeCacheRequest("fallback", cacheKey, cacheOrigin),
            );
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as AdminUptimeResponse;
                fallbackUptimeCache.set(cacheKey, parsed);
                return parsed;
            }
        } catch {
            // Ignore edge cache fallback read failure.
        }
    }
    return null;
}

function writeEdgeCache(
    edgeCache: Cache | null,
    kind: "fresh" | "fallback",
    cacheKey: string,
    cacheOrigin: string,
    payload: unknown,
    maxAgeSeconds: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    if (!edgeCache) {
        return;
    }
    const work = edgeCache
        .put(
            edgeCacheRequest(kind, cacheKey, cacheOrigin),
            new Response(JSON.stringify(payload), {
                headers: {
                    "Content-Type": "application/json",
                    "Cache-Control": `public, max-age=${maxAgeSeconds}`,
                },
            }),
        )
        .catch(() => undefined);
    if (waitUntilFn) {
        waitUntilFn(work);
    } else {
        void work;
    }
}

export function resetPublicUptimeCacheForTest(): void {
    responseMemoryCache.clear();
    fallbackUptimeCache.clear();
    inFlightPublicUptime.clear();
}

export interface FetchPublicUptimeOptions {
    nowMs?: number;
    fetchImpl?: FetchLike;
    waitUntil?: (promise: Promise<unknown>) => void;
    cacheOrigin?: string;
}

/**
 * Fetches a sanitized public uptime snapshot backed by:
 * 1. Per-isolate memory cache (60s healthy / 15s outage)
 * 2. Cloudflare Edge Cache (`caches.default`) per PoP
 * 3. In-flight request coalescing so traffic spikes emit at most 1 upstream Railway RPC/min/PoP
 * 4. 24h last-known-good uptime fallback so `/uptime` stays informative even during a bot outage
 */
export async function fetchPublicUptime(
    env: EnvRecord,
    window: UptimeWindow = "72h",
    options?: FetchPublicUptimeOptions,
): Promise<PublicUptimeResponse> {
    const nowMs = options?.nowMs ?? Date.now();
    const baseUrl = readEnvString(env, "VOICETT_API_BASE_URL") ?? "";
    const cacheKey = `${baseUrl}|${window}`;
    const cacheOrigin = options?.cacheOrigin ?? DEFAULT_CACHE_ORIGIN;
    const edgeCache = options?.fetchImpl ? null : getEdgeCache();

    const cached = await readFreshCache(edgeCache, cacheKey, cacheOrigin, nowMs);
    if (cached) {
        return cached;
    }

    const existing = inFlightPublicUptime.get(cacheKey);
    if (existing) {
        return existing;
    }

    const work = (async (): Promise<PublicUptimeResponse> => {
        const checkedAt = new Date(nowMs).toISOString();
        const [healthResult, uptimeResult] = await Promise.allSettled([
            fetchVoicettHealth(env, options?.fetchImpl),
            fetchVoicettUptime(env, window, {
                fetchImpl: options?.fetchImpl,
                refresh: true,
            }),
        ]);

        const health = healthResult.status === "fulfilled" ? healthResult.value.health : null;
        const liveUptime =
            uptimeResult.status === "fulfilled" ? sanitizeUptime(uptimeResult.value) : null;

        let status: PublicServiceStatus;
        if (!health && !liveUptime) {
            status = "outage";
        } else if (health) {
            const httpOk = health.status.toLowerCase() === "ok";
            const discordConnected = health.modules?.voicett !== false;
            status = httpOk && discordConnected ? "operational" : "degraded";
        } else {
            // /v1/admin/uptime succeeded even if /health timed out briefly.
            status = "degraded";
        }

        let uptimePayload = liveUptime;
        let stale = false;
        if (uptimePayload) {
            fallbackUptimeCache.set(cacheKey, uptimePayload);
            writeEdgeCache(
                edgeCache,
                "fallback",
                cacheKey,
                cacheOrigin,
                uptimePayload,
                PUBLIC_UPTIME_FALLBACK_TTL_SECONDS,
                options?.waitUntil,
            );
        } else {
            const fallback = await readFallbackUptime(edgeCache, cacheKey, cacheOrigin);
            if (fallback) {
                uptimePayload = fallback;
                stale = true;
            }
        }

        const response: PublicUptimeResponse = {
            status,
            checked_at: checkedAt,
            window,
            uptime: uptimePayload,
            stale,
        };

        const ttlMs = ttlForStatus(status);
        responseMemoryCache.set(cacheKey, {
            value: response,
            expiresAt: nowMs + ttlMs,
        });
        writeEdgeCache(
            edgeCache,
            "fresh",
            cacheKey,
            cacheOrigin,
            response,
            Math.floor(ttlMs / 1000),
            options?.waitUntil,
        );

        return response;
    })();

    inFlightPublicUptime.set(cacheKey, work);
    try {
        return await work;
    } finally {
        if (inFlightPublicUptime.get(cacheKey) === work) {
            inFlightPublicUptime.delete(cacheKey);
        }
    }
}
