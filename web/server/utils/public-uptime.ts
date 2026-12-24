import type {
    AdminUptimeResponse,
    PublicServiceStatus,
    PublicUptimeResponse,
    UptimeWindow,
} from "../../shared/types/voicett";
import { type EnvRecord, readEnvString } from "./env";
import { extractPathnameFast } from "./security-request";
import {
    monitorStatusToPublicStatus,
    queryD1MonitorState,
    queryD1UptimeSnapshot,
    readD1Database,
} from "./uptime-monitor";
import { type FetchLike, fetchVoicettHealth } from "./voicett-client";

export const PUBLIC_UPTIME_FRESH_TTL_MS = 60_000;
export const PUBLIC_UPTIME_OUTAGE_TTL_MS = 15_000;
const PUBLIC_UPTIME_SWR_MS = 300_000;
const PUBLIC_UPTIME_OUTAGE_SWR_MS = 60_000;
const SWR_REVALIDATE_COOLDOWN_MS = 10_000;
export const MONITOR_STATE_MAX_AGE_SECONDS = 5 * 60;
const NON_CACHEABLE_CC_RE = /\b(?:private|no-store)\b/i;

/**
 * Checks whether a request URL targets the cacheable `/uptime` (or `/uptime/`) HTML route
 * with no query string, avoiding `new URL(...)` allocation on every incoming request.
 */
export function isCacheableUptimeHtmlUrl(rawUrl: string): boolean {
    const qIdx = rawUrl.indexOf("?");
    if (qIdx >= 0 && qIdx < rawUrl.length - 1) {
        return false;
    }
    const pathname = extractPathnameFast(rawUrl);
    return pathname === "/uptime" || pathname === "/uptime/";
}

/**
 * Verifies a rendered `/uptime` response is safe to store in the shared Cloudflare Edge Cache.
 */
export function isCacheableUptimeHtmlResponse(res: Response): boolean {
    if (res.status !== 200) {
        return false;
    }
    if (res.headers.get("x-uptime-cache") === "HIT" || res.headers.has("set-cookie")) {
        return false;
    }
    const cacheControl = res.headers.get("cache-control");
    if (cacheControl && NON_CACHEABLE_CC_RE.test(cacheControl)) {
        return false;
    }
    const contentType = res.headers.get("content-type") ?? "";
    return contentType.includes("text/html");
}

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

const responseMemoryCache = new Map<string, MemoryCacheEntry<PublicUptimeResponse>>();
const swrRevalidateCooldown = new Map<string, number>();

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

function edgeCacheRequest(key: string): Request {
    return new Request(
        `${DEFAULT_CACHE_ORIGIN}/__internal-cache/public-uptime-v3/fresh/${encodeURIComponent(key)}`,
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
            ...(typeof b.degraded_minutes === "number"
                ? { degraded_minutes: b.degraded_minutes }
                : {}),
            ...(typeof b.down_minutes === "number" ? { down_minutes: b.down_minutes } : {}),
            ...(typeof b.restart_count === "number" ? { restart_count: b.restart_count } : {}),
        })),
    };
}

function ttlForStatus(status: PublicServiceStatus): number {
    return status === "outage" ? PUBLIC_UPTIME_OUTAGE_TTL_MS : PUBLIC_UPTIME_FRESH_TTL_MS;
}

function swrForStatus(status: PublicServiceStatus): number {
    return status === "outage" ? PUBLIC_UPTIME_OUTAGE_SWR_MS : PUBLIC_UPTIME_SWR_MS;
}

interface CacheLookupResult {
    value: PublicUptimeResponse;
    isStale: boolean;
}

async function readCacheEntry(
    edgeCache: Cache | null,
    cacheKey: string,
    nowMs: number,
    allowSwr: boolean,
): Promise<CacheLookupResult | null> {
    const mem = responseMemoryCache.get(cacheKey);
    if (mem && mem.expiresAt > nowMs) {
        return { value: mem.value, isStale: false };
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(edgeCacheRequest(cacheKey));
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as PublicUptimeResponse;
                const checkedMs = Date.parse(parsed.checked_at);
                const freshTtl = ttlForStatus(parsed.status);
                const freshUntil = Number.isFinite(checkedMs)
                    ? checkedMs + freshTtl
                    : nowMs + freshTtl;
                if (freshUntil > nowMs) {
                    responseMemoryCache.set(cacheKey, { value: parsed, expiresAt: freshUntil });
                    return { value: parsed, isStale: false };
                }
                if (allowSwr) {
                    const swrUntil = freshUntil + swrForStatus(parsed.status);
                    if (swrUntil > nowMs) {
                        return { value: parsed, isStale: true };
                    }
                }
            }
        } catch {
            // Fall through to D1 read on edge cache errors.
        }
    }
    return null;
}

function writeEdgeCache(
    edgeCache: Cache | null,
    cacheKey: string,
    payload: PublicUptimeResponse,
    maxAgeSeconds: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    if (!edgeCache) {
        return;
    }
    const work = edgeCache
        .put(
            edgeCacheRequest(cacheKey),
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
    swrRevalidateCooldown.clear();
}

export interface FetchPublicUptimeOptions {
    nowMs?: number;
    fetchImpl?: FetchLike;
    waitUntil?: (promise: Promise<unknown>) => void;
    cacheOrigin?: string;
    edgeCache?: Cache | null;
}

async function probeLiveStatusFallback(
    env: EnvRecord,
    fetchImpl?: FetchLike,
): Promise<PublicServiceStatus> {
    try {
        const { health } = await fetchVoicettHealth(env, fetchImpl);
        const httpOk = health.status.toLowerCase() === "ok";
        if (!httpOk) {
            return "degraded";
        }
        const discordConnected = health.modules?.voicett !== false;
        if (discordConnected) {
            return "operational";
        }
        // Align with uptime-monitor.ts: seamless handoff cutover (draining old container or
        // resuming new container with boot_mode === "handoff_pending") is not an outage/degradation.
        if (health.draining === true || health.boot_mode === "handoff_pending") {
            return "operational";
        }
        return "degraded";
    } catch {
        return "outage";
    }
}

async function computeFreshPublicUptime(
    env: EnvRecord,
    window: UptimeWindow,
    cacheKey: string,
    edgeCache: Cache | null,
    nowMs: number,
    options?: FetchPublicUptimeOptions,
): Promise<PublicUptimeResponse> {
    const nowSec = Math.floor(nowMs / 1000);
    const checkedAt = new Date(nowMs).toISOString();
    const db = readD1Database(env);

    let uptimePayload: AdminUptimeResponse | null = null;
    let status: PublicServiceStatus = "unknown";
    let stale = false;

    if (db) {
        try {
            const [snapshot, monitorState] = await Promise.all([
                queryD1UptimeSnapshot(db, window, nowMs),
                queryD1MonitorState(db),
            ]);
            uptimePayload = sanitizeUptime(snapshot);

            const stateFresh =
                monitorState !== null &&
                nowSec - monitorState.last_checked_at <= MONITOR_STATE_MAX_AGE_SECONDS;

            if (stateFresh && monitorState) {
                status = monitorStatusToPublicStatus(monitorState.last_status);
                stale = false;
            } else {
                status = await probeLiveStatusFallback(env, options?.fetchImpl);
                stale = monitorState !== null;
            }
        } catch {
            // Gracefully degrade (e.g. unmigrated local D1) instead of returning HTTP 500.
            status = await probeLiveStatusFallback(env, options?.fetchImpl);
        }
    } else {
        status = await probeLiveStatusFallback(env, options?.fetchImpl);
    }

    const response: PublicUptimeResponse = {
        status,
        checked_at: checkedAt,
        window,
        uptime: uptimePayload,
        stale,
    };

    const ttlMs = ttlForStatus(status);
    const edgeStoreSeconds = Math.floor((ttlMs + swrForStatus(status)) / 1000);
    responseMemoryCache.set(cacheKey, {
        value: response,
        expiresAt: nowMs + ttlMs,
    });
    swrRevalidateCooldown.delete(cacheKey);
    writeEdgeCache(edgeCache, cacheKey, response, edgeStoreSeconds, options?.waitUntil);

    return response;
}

/**
 * Fetches a sanitized public uptime snapshot backed directly by D1 finalized Cron records:
 * 1. Per-isolate resolved-value memory cache (60s operational/degraded, 15s outage)
 * 2. Cloudflare Edge Cache (`caches.default`) per PoP with canonical origin & SWR refresh
 * 3. Zero Railway HTTP traffic while D1 Cron monitor state is fresh (<= 5 min),
 *    with automatic live `/health` fallback only during initial bootstrap or monitor stalls.
 *    (No cross-request in-flight Promise sharing to respect Cloudflare Workers I/O isolation.)
 */
export async function fetchPublicUptime(
    env: EnvRecord,
    window: UptimeWindow = "72h",
    options?: FetchPublicUptimeOptions,
): Promise<PublicUptimeResponse> {
    const nowMs = options?.nowMs ?? Date.now();
    const baseUrl = readEnvString(env, "VOICETT_API_BASE_URL") ?? "";
    const cacheKey = `${baseUrl}|${window}`;
    const edgeCache =
        options?.edgeCache !== undefined
            ? options.edgeCache
            : options?.fetchImpl
              ? null
              : getEdgeCache();

    const cached = await readCacheEntry(edgeCache, cacheKey, nowMs, Boolean(options?.waitUntil));
    if (cached) {
        if (cached.isStale && options?.waitUntil) {
            const cooldownUntil = swrRevalidateCooldown.get(cacheKey) ?? 0;
            if (cooldownUntil <= nowMs) {
                const guardUntil = nowMs + SWR_REVALIDATE_COOLDOWN_MS;
                swrRevalidateCooldown.set(cacheKey, guardUntil);
                responseMemoryCache.set(cacheKey, {
                    value: cached.value,
                    expiresAt: guardUntil,
                });
                options.waitUntil(
                    computeFreshPublicUptime(env, window, cacheKey, edgeCache, nowMs, options).catch(
                        () => undefined,
                    ),
                );
            }
        }
        return cached.value;
    }

    return computeFreshPublicUptime(env, window, cacheKey, edgeCache, nowMs, options);
}
