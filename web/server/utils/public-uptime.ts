import type {
    AdminUptimeResponse,
    PublicServiceStatus,
    PublicUptimeResponse,
    UptimeWindow,
} from "../../shared/types/voicett";
import { type EnvRecord, readEnvString } from "./env";
import {
    monitorStatusToPublicStatus,
    queryD1MonitorState,
    queryD1UptimeSnapshot,
    readD1Database,
} from "./uptime-monitor";
import { type FetchLike, fetchVoicettHealth } from "./voicett-client";

export const PUBLIC_UPTIME_FRESH_TTL_MS = 60_000;
export const PUBLIC_UPTIME_OUTAGE_TTL_MS = 15_000;
export const MONITOR_STATE_MAX_AGE_SECONDS = 5 * 60;

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

const responseMemoryCache = new Map<string, MemoryCacheEntry<PublicUptimeResponse>>();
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

function edgeCacheRequest(key: string, origin: string): Request {
    return new Request(
        `${origin}/__internal-cache/public-uptime-v2/fresh/${encodeURIComponent(key)}`,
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
            const cachedRes = await edgeCache.match(edgeCacheRequest(cacheKey, cacheOrigin));
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as PublicUptimeResponse;
                const checkedMs = Date.parse(parsed.checked_at);
                const expiresAt = Number.isFinite(checkedMs)
                    ? checkedMs + ttlForStatus(parsed.status)
                    : nowMs + PUBLIC_UPTIME_FRESH_TTL_MS;
                if (expiresAt > nowMs) {
                    responseMemoryCache.set(cacheKey, { value: parsed, expiresAt });
                    return parsed;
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
    cacheOrigin: string,
    payload: PublicUptimeResponse,
    maxAgeSeconds: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    if (!edgeCache) {
        return;
    }
    const work = edgeCache
        .put(
            edgeCacheRequest(cacheKey, cacheOrigin),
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
    inFlightPublicUptime.clear();
}

export interface FetchPublicUptimeOptions {
    nowMs?: number;
    fetchImpl?: FetchLike;
    waitUntil?: (promise: Promise<unknown>) => void;
    cacheOrigin?: string;
}

async function probeLiveStatusFallback(
    env: EnvRecord,
    fetchImpl?: FetchLike,
): Promise<PublicServiceStatus> {
    try {
        const { health } = await fetchVoicettHealth(env, fetchImpl);
        const httpOk = health.status.toLowerCase() === "ok";
        const discordConnected = health.modules?.voicett !== false;
        return httpOk && discordConnected ? "operational" : "degraded";
    } catch {
        return "outage";
    }
}

/**
 * Fetches a sanitized public uptime snapshot backed directly by D1 finalized Cron records:
 * 1. Per-isolate memory cache (60s operational/degraded, 15s outage)
 * 2. Cloudflare Edge Cache (`caches.default`) per PoP
 * 3. In-flight request coalescing
 * 4. Zero Railway HTTP traffic while D1 Cron monitor state is fresh (<= 5 min),
 *    with automatic live `/health` fallback only during initial bootstrap or monitor stalls.
 */
export async function fetchPublicUptime(
    env: EnvRecord,
    window: UptimeWindow = "72h",
    options?: FetchPublicUptimeOptions,
): Promise<PublicUptimeResponse> {
    const nowMs = options?.nowMs ?? Date.now();
    const nowSec = Math.floor(nowMs / 1000);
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
        const db = readD1Database(env);

        let uptimePayload: AdminUptimeResponse | null = null;
        let status: PublicServiceStatus = "unknown";
        let stale = false;

        if (db) {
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
        responseMemoryCache.set(cacheKey, {
            value: response,
            expiresAt: nowMs + ttlMs,
        });
        writeEdgeCache(
            edgeCache,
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
