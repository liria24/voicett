import { eq } from "drizzle-orm";

import { PUBLIC_I18N_LOCALES } from "../../shared/constants/i18n";
import type {
    AdminChangelogItem,
    PublicChangelogEntry,
    PublicChangelogResponse,
} from "../../shared/types/voicett";
import {
    extractChangelogLeadParagraph,
    normalizeChangelogCategories,
} from "../../shared/utils/changelog-text";
import { changelogCache } from "../databases/default";
import { parseChangelogMarkdownNodes } from "./changelog-markdown";
import { resolveAppDatabase } from "./d1";
import {
    changelogFeedCacheUrl,
    changelogHtmlCacheUrl,
    edgeCacheRequest as buildScopedEdgeCacheRequest,
    getEdgeCache,
    scheduleWork,
    writeEdgeJsonCache,
} from "./edge-cache";
import { isRecord, readEnvString } from "./env";
import type { EnvRecord } from "./env";
import { extractPathnameFast } from "./security-request";
import { fetchVoicettChangelog } from "./voicett-client";
import type { FetchLike } from "./voicett-client";

export const PUBLIC_CHANGELOG_FRESH_TTL_MS = 5 * 60_000;
const PUBLIC_CHANGELOG_EDGE_SWR_MS = 10 * 60_000;
const PUBLIC_CHANGELOG_D1_STALE_MAX_MS = 24 * 60 * 60_000;
const SWR_REVALIDATE_COOLDOWN_MS = 15_000;
const D1_CACHE_KEY = "published:v2";
const MAX_D1_SNAPSHOT_BYTES = 1_500_000;
const NON_CACHEABLE_CC_RE = /\b(?:private|no-store)\b/i;

export function isCacheableChangelogHtmlUrl(rawUrl: string): boolean {
    const qIdx = rawUrl.indexOf("?");
    if (qIdx >= 0 && qIdx < rawUrl.length - 1) {
        return false;
    }
    const pathname = extractPathnameFast(rawUrl);
    return pathname === "/changelog" || pathname === "/changelog/";
}

export function isCacheableChangelogHtmlResponse(res: Response): boolean {
    if (res.status !== 200) {
        return false;
    }
    if (res.headers.get("x-changelog-cache") === "HIT" || res.headers.has("set-cookie")) {
        return false;
    }
    const cacheControl = res.headers.get("cache-control");
    if (cacheControl && NON_CACHEABLE_CC_RE.test(cacheControl)) {
        return false;
    }
    const contentType = res.headers.get("content-type") ?? "";
    return contentType.includes("text/html");
}

interface MemoryCacheEntry {
    value: PublicChangelogResponse;
    expiresAt: number;
}

const memoryCache = new Map<string, MemoryCacheEntry>();
const swrRevalidateCooldown = new Map<string, number>();

function changelogEdgeCacheKey(env: EnvRecord): string {
    const baseUrl = readEnvString(env, "VOICETT_API_BASE_URL") ?? "";
    return `${baseUrl}|published:v2`;
}

function edgeCacheReq(cacheKey: string): Request {
    return buildScopedEdgeCacheRequest("/__internal-cache/public-changelog-v2", "fresh", cacheKey);
}

export function sanitizePublicChangelogItems(
    items: readonly AdminChangelogItem[],
): PublicChangelogEntry[] {
    const out: PublicChangelogEntry[] = [];
    for (const item of items) {
        if (item.status !== "published") {
            continue;
        }
        const categories = normalizeChangelogCategories(item.categories) ?? ["feature"];
        const version = item.version || item.slug;
        out.push({
            id: item.id,
            slug: version,
            version,
            categories,
            title_ja: item.title_ja,
            body_ja: item.body_ja,
            title_en: item.title_en,
            body_en: item.body_en,
            published_at: item.published_at ?? item.updated_at,
        });
    }
    return out;
}

/**
 * Sanitizes published entries and pre-parses JA/EN Markdown into hardened Comark AST nodes
 * once at cache-fill time so public `/changelog` renders zero-XSS SSR with zero client parser cost.
 */
export async function hydratePublicChangelogItems(
    items: readonly AdminChangelogItem[],
): Promise<PublicChangelogEntry[]> {
    const base = sanitizePublicChangelogItems(items);
    return Promise.all(
        base.map(async (entry) => {
            const leadJa = extractChangelogLeadParagraph(entry.body_ja);
            const leadEn = entry.body_en.trim() ? extractChangelogLeadParagraph(entry.body_en) : "";
            const [bodyJaNodes, bodyEnNodes] = await Promise.all([
                parseChangelogMarkdownNodes(entry.body_ja),
                entry.body_en.trim()
                    ? parseChangelogMarkdownNodes(entry.body_en)
                    : Promise.resolve([]),
            ]);
            return {
                ...entry,
                lead_ja: leadJa,
                // Avoid duplicating raw Markdown alongside parsed AST in D1 / Edge / SSR payloads.
                body_ja: bodyJaNodes.length > 0 ? "" : entry.body_ja,
                body_ja_nodes: bodyJaNodes,
                lead_en: leadEn,
                body_en: bodyEnNodes.length > 0 ? "" : entry.body_en,
                body_en_nodes: bodyEnNodes,
            };
        }),
    );
}

function parseCachedPayload(raw: unknown): PublicChangelogResponse | null {
    if (!isRecord(raw) || typeof raw.checked_at !== "string" || !Array.isArray(raw.items)) {
        return null;
    }
    const items: PublicChangelogEntry[] = [];
    for (const item of raw.items) {
        if (!isRecord(item) || typeof item.id !== "number" || typeof item.title_ja !== "string") {
            continue;
        }
        const categories = normalizeChangelogCategories(item.categories) ?? ["feature"];
        const version =
            typeof item.version === "string" && item.version
                ? item.version
                : typeof item.slug === "string"
                  ? item.slug
                  : "";
        if (!version) {
            continue;
        }
        items.push({
            id: item.id,
            slug: version,
            version,
            categories,
            title_ja: item.title_ja,
            ...(typeof item.lead_ja === "string" ? { lead_ja: item.lead_ja } : {}),
            body_ja: typeof item.body_ja === "string" ? item.body_ja : "",
            body_ja_nodes: Array.isArray(item.body_ja_nodes)
                ? (item.body_ja_nodes as PublicChangelogEntry["body_ja_nodes"])
                : undefined,
            title_en: typeof item.title_en === "string" ? item.title_en : "",
            ...(typeof item.lead_en === "string" ? { lead_en: item.lead_en } : {}),
            body_en: typeof item.body_en === "string" ? item.body_en : "",
            body_en_nodes: Array.isArray(item.body_en_nodes)
                ? (item.body_en_nodes as PublicChangelogEntry["body_en_nodes"])
                : undefined,
            published_at: typeof item.published_at === "string" ? item.published_at : "",
        });
    }
    return {
        checked_at: raw.checked_at,
        stale: raw.stale === true,
        items,
    };
}

async function readD1Snapshot(
    env: EnvRecord,
    nowMs: number,
): Promise<{ payload: PublicChangelogResponse; fresh: boolean; expiresAtMs: number } | null> {
    const db = resolveAppDatabase(env);
    if (!db) {
        return null;
    }
    try {
        const rows = await db
            .select({
                payloadJson: changelogCache.payloadJson,
                fetchedAt: changelogCache.fetchedAt,
                expiresAt: changelogCache.expiresAt,
            })
            .from(changelogCache)
            .where(eq(changelogCache.cacheKey, D1_CACHE_KEY))
            .limit(1);
        const row = rows[0];
        if (!row) {
            return null;
        }
        const parsedRaw: unknown = JSON.parse(row.payloadJson);
        const parsed = parseCachedPayload(parsedRaw);
        if (!parsed) {
            return null;
        }
        const nowSec = Math.floor(nowMs / 1000);
        if (row.expiresAt > nowSec) {
            return {
                payload: { ...parsed, stale: false },
                fresh: true,
                expiresAtMs: row.expiresAt * 1000,
            };
        }
        const maxStaleSec = row.fetchedAt + Math.floor(PUBLIC_CHANGELOG_D1_STALE_MAX_MS / 1000);
        if (maxStaleSec > nowSec) {
            return {
                payload: { ...parsed, stale: true },
                fresh: false,
                expiresAtMs: row.expiresAt * 1000,
            };
        }
        return null;
    } catch {
        return null;
    }
}

function serializeBoundedSnapshot(payload: PublicChangelogResponse): string {
    const items = [...payload.items];
    let json = JSON.stringify({ ...payload, stale: false, items });
    while (json.length > MAX_D1_SNAPSHOT_BYTES && items.length > 1) {
        items.pop();
        json = JSON.stringify({ ...payload, stale: false, items });
    }
    return json;
}

async function writeD1Snapshot(
    env: EnvRecord,
    payload: PublicChangelogResponse,
    nowMs: number,
): Promise<void> {
    const db = resolveAppDatabase(env);
    if (!db) {
        return;
    }
    const fetchedAt = Math.floor(nowMs / 1000);
    const expiresAt = fetchedAt + Math.floor(PUBLIC_CHANGELOG_FRESH_TTL_MS / 1000);
    const json = serializeBoundedSnapshot(payload);
    try {
        await db
            .insert(changelogCache)
            .values({
                cacheKey: D1_CACHE_KEY,
                payloadJson: json,
                fetchedAt,
                expiresAt,
            })
            .onConflictDoUpdate({
                target: changelogCache.cacheKey,
                set: {
                    payloadJson: json,
                    fetchedAt,
                    expiresAt,
                },
            });
    } catch {
        // Ignore unmigrated local D1 or transient write failures.
    }
}

async function expireD1Snapshot(env: EnvRecord): Promise<void> {
    const db = resolveAppDatabase(env);
    if (!db) {
        return;
    }
    try {
        await db
            .update(changelogCache)
            .set({ expiresAt: 0 })
            .where(eq(changelogCache.cacheKey, D1_CACHE_KEY));
    } catch {
        // Ignore transient D1 errors.
    }
}

async function readEdgeSnapshot(
    edgeCache: Cache | null,
    cacheKey: string,
    nowMs: number,
    allowSwr: boolean,
): Promise<{ value: PublicChangelogResponse; isStale: boolean } | null> {
    if (!edgeCache) {
        return null;
    }
    try {
        const res = await edgeCache.match(edgeCacheReq(cacheKey));
        if (!res) {
            return null;
        }
        const raw: unknown = await res.json();
        const parsed = parseCachedPayload(raw);
        if (!parsed) {
            return null;
        }
        const checkedMs = Date.parse(parsed.checked_at);
        const freshUntil = Number.isFinite(checkedMs)
            ? checkedMs + PUBLIC_CHANGELOG_FRESH_TTL_MS
            : nowMs + PUBLIC_CHANGELOG_FRESH_TTL_MS;
        if (freshUntil > nowMs) {
            memoryCache.set(cacheKey, { value: parsed, expiresAt: freshUntil });
            return { value: parsed, isStale: false };
        }
        if (allowSwr && freshUntil + PUBLIC_CHANGELOG_EDGE_SWR_MS > nowMs) {
            return { value: parsed, isStale: true };
        }
    } catch {
        // Fall through to D1 / Go fetch.
    }
    return null;
}

export function resetPublicChangelogCacheForTest(): void {
    memoryCache.clear();
    swrRevalidateCooldown.clear();
}

export interface FetchPublicChangelogOptions {
    nowMs?: number;
    fetchImpl?: FetchLike;
    token?: string;
    waitUntil?: (promise: Promise<unknown>) => void;
    edgeCache?: Cache | null;
    forceRefresh?: boolean;
}

async function fetchLiveFromGo(
    env: EnvRecord,
    cacheKey: string,
    edgeCache: Cache | null,
    nowMs: number,
    options?: FetchPublicChangelogOptions,
): Promise<PublicChangelogResponse> {
    const res = await fetchVoicettChangelog(env, "published", 100, {
        fetchImpl: options?.fetchImpl,
        token: options?.token,
        refresh: true,
    });
    const hydrated = await hydratePublicChangelogItems(res.items);
    const payload: PublicChangelogResponse = {
        checked_at: new Date(nowMs).toISOString(),
        stale: false,
        items: hydrated,
    };
    const edgeStoreSec = Math.floor(
        (PUBLIC_CHANGELOG_FRESH_TTL_MS + PUBLIC_CHANGELOG_EDGE_SWR_MS) / 1000,
    );
    memoryCache.set(cacheKey, {
        value: payload,
        expiresAt: nowMs + PUBLIC_CHANGELOG_FRESH_TTL_MS,
    });
    swrRevalidateCooldown.delete(cacheKey);
    writeEdgeJsonCache(
        edgeCache,
        edgeCacheReq(cacheKey),
        payload,
        edgeStoreSec,
        options?.waitUntil,
    );
    const d1Write = writeD1Snapshot(env, payload, nowMs);
    if (options?.waitUntil) {
        scheduleWork(d1Write, options.waitUntil);
    } else {
        await d1Write;
    }
    return payload;
}

/**
 * Fetches published changelog entries through a 3-tier Sleep-Safe cache:
 * 1. Per-isolate resolved-value memory cache (5m TTL)
 * 2. Cloudflare Edge Cache (5m fresh + 10m SWR)
 * 3. D1 `changelog_cache` SWR (5m fresh + 24h stale fallback on Go outage)
 * 4. OIDC-authenticated Go `/v1/admin/changelog?status=published`
 */
export async function fetchPublicChangelog(
    env: EnvRecord,
    options?: FetchPublicChangelogOptions,
): Promise<PublicChangelogResponse> {
    const nowMs = options?.nowMs ?? Date.now();
    const cacheKey = changelogEdgeCacheKey(env);
    const edgeCache =
        options?.edgeCache !== undefined
            ? options.edgeCache
            : options?.fetchImpl
              ? null
              : getEdgeCache();

    if (!options?.forceRefresh) {
        const mem = memoryCache.get(cacheKey);
        if (mem && mem.expiresAt > nowMs) {
            return mem.value;
        }

        const edgeHit = await readEdgeSnapshot(
            edgeCache,
            cacheKey,
            nowMs,
            Boolean(options?.waitUntil),
        );
        if (edgeHit) {
            if (edgeHit.isStale && options?.waitUntil) {
                const cooldownUntil = swrRevalidateCooldown.get(cacheKey) ?? 0;
                if (cooldownUntil <= nowMs) {
                    const guardUntil = nowMs + SWR_REVALIDATE_COOLDOWN_MS;
                    swrRevalidateCooldown.set(cacheKey, guardUntil);
                    memoryCache.set(cacheKey, { value: edgeHit.value, expiresAt: guardUntil });
                    scheduleWork(
                        fetchLiveFromGo(env, cacheKey, edgeCache, nowMs, options),
                        options.waitUntil,
                    );
                }
            }
            return edgeHit.value;
        }
    }

    const d1Snap = options?.forceRefresh ? null : await readD1Snapshot(env, nowMs);
    if (d1Snap?.fresh) {
        const edgeStoreSec = Math.floor(
            (PUBLIC_CHANGELOG_FRESH_TTL_MS + PUBLIC_CHANGELOG_EDGE_SWR_MS) / 1000,
        );
        memoryCache.set(cacheKey, {
            value: d1Snap.payload,
            expiresAt: Math.min(nowMs + PUBLIC_CHANGELOG_FRESH_TTL_MS, d1Snap.expiresAtMs),
        });
        writeEdgeJsonCache(
            edgeCache,
            edgeCacheReq(cacheKey),
            d1Snap.payload,
            edgeStoreSec,
            options?.waitUntil,
        );
        return d1Snap.payload;
    }

    try {
        return await fetchLiveFromGo(env, cacheKey, edgeCache, nowMs, options);
    } catch {
        if (d1Snap) {
            memoryCache.set(cacheKey, {
                value: d1Snap.payload,
                expiresAt: nowMs + SWR_REVALIDATE_COOLDOWN_MS,
            });
            return d1Snap.payload;
        }
        const emptyStale: PublicChangelogResponse = {
            checked_at: new Date(nowMs).toISOString(),
            stale: true,
            items: [],
        };
        memoryCache.set(cacheKey, {
            value: emptyStale,
            expiresAt: nowMs + SWR_REVALIDATE_COOLDOWN_MS,
        });
        return emptyStale;
    }
}

/**
 * Synchronously updates D1 `changelog_cache` first, then refreshes/purges Edge JSON,
 * locale HTML caches, and Atom feed caches in strict order.
 */
export async function refreshAndPurgePublicChangelogCaches(
    env: EnvRecord,
    options?: {
        nowMs?: number;
        fetchImpl?: FetchLike;
        token?: string;
        edgeCache?: Cache | null;
        prefetchedItems?: readonly AdminChangelogItem[];
    },
): Promise<void> {
    const nowMs = options?.nowMs ?? Date.now();
    const cacheKey = changelogEdgeCacheKey(env);
    memoryCache.delete(cacheKey);
    swrRevalidateCooldown.delete(cacheKey);

    const edgeCache =
        options?.edgeCache !== undefined
            ? options.edgeCache
            : options?.fetchImpl
              ? null
              : getEdgeCache();

    let freshPayload: PublicChangelogResponse | null = null;
    try {
        const sourceItems =
            options?.prefetchedItems ??
            (
                await fetchVoicettChangelog(env, "published", 100, {
                    fetchImpl: options?.fetchImpl,
                    token: options?.token,
                    refresh: true,
                })
            ).items;
        const hydrated = await hydratePublicChangelogItems(sourceItems);
        freshPayload = {
            checked_at: new Date(nowMs).toISOString(),
            stale: false,
            items: hydrated,
        };
        await writeD1Snapshot(env, freshPayload, nowMs);
        memoryCache.set(cacheKey, {
            value: freshPayload,
            expiresAt: nowMs + PUBLIC_CHANGELOG_FRESH_TTL_MS,
        });
    } catch {
        await expireD1Snapshot(env);
    }

    if (!edgeCache) {
        return;
    }

    const edgeTasks: Array<Promise<unknown>> = [];
    if (freshPayload) {
        const edgeStoreSec = Math.floor(
            (PUBLIC_CHANGELOG_FRESH_TTL_MS + PUBLIC_CHANGELOG_EDGE_SWR_MS) / 1000,
        );
        edgeTasks.push(
            edgeCache
                .put(
                    edgeCacheReq(cacheKey),
                    new Response(JSON.stringify(freshPayload), {
                        status: 200,
                        headers: {
                            "Content-Type": "application/json; charset=utf-8",
                            "Cache-Control": `public, max-age=${edgeStoreSec}`,
                        },
                    }),
                )
                .catch(() => undefined),
        );
    } else {
        edgeTasks.push(edgeCache.delete(edgeCacheReq(cacheKey)).catch(() => false));
    }
    for (const loc of PUBLIC_I18N_LOCALES) {
        edgeTasks.push(
            edgeCache.delete(new Request(changelogHtmlCacheUrl(loc))).catch(() => false),
            edgeCache.delete(new Request(changelogFeedCacheUrl(loc))).catch(() => false),
        );
    }
    await Promise.allSettled(edgeTasks);
}
