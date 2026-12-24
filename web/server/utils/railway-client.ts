import type {
    CostRange,
    RailwayBillingMeta,
    RailwayCostBreakdownItem,
    RailwayCostSnapshot,
    RailwayDeploymentInfo,
    RailwayMetricPoint,
    RailwayMetricSeries,
    RailwayVolumeStatus,
} from "../../shared/types/railway";
import { type EnvRecord, isRecord, readEnvString } from "./env";
import type { FetchLike } from "./voicett-client";

const RAILWAY_GRAPHQL_ENDPOINT = "https://backboard.railway.com/graphql/v2";
const RAILWAY_TIMEOUT_MS = 8000;
const RAILWAY_CACHE_TTL_MS = 120_000;
export const RAILWAY_DEGRADED_CACHE_TTL_MS = 20_000;
const RAILWAY_EMPTY_METRICS_TTL_MS = 60_000;
const MAX_RAILWAY_CACHE_ENTRIES = 64;
// Plan & billing cycle metadata rarely changes, so cache for 6 hours (auto-invalidated on cycle rollover).
export const RAILWAY_META_CACHE_TTL_MS = 6 * 60 * 60 * 1000;
const ROLLING_RUN_RATE_WINDOW_MS = 7 * 24 * 3600 * 1000;
const MIN_OBSERVED_WINDOW_MS = 15 * 60 * 1000;
const DEFAULT_CYCLE_DAYS = 30;
const DAY_MS = 24 * 3600 * 1000;
const MAX_CHART_POINTS = 180;

const USAGE_MEASUREMENTS = [
    "CPU_USAGE",
    "MEMORY_USAGE_GB",
    "DISK_USAGE_GB",
    "NETWORK_TX_GB",
] as const;

// Only request the two series actually plotted on the Cost dashboard.
const METRIC_MEASUREMENTS = ["CPU_USAGE", "MEMORY_USAGE_GB"] as const;

// Railway published Hobby/Pro container metered rates (USD per usage unit returned by `usage`):
// 30-day baseline = 43,200 minutes
// CPU_USAGE: vCPU-min ($20/vCPU/mo = 20 / 43200)
// MEMORY_USAGE_GB: GB-min ($10/GB/mo = 10 / 43200)
// DISK_USAGE_GB: GB-min ($0.15/GB/mo = 0.15 / 43200)
// NETWORK_TX_GB: GB egress ($0.05/GB)
const MINUTES_PER_30D_MONTH = 30 * 24 * 60;
const RAILWAY_UNIT_META: Record<
    string,
    { label: string; unit: string; usdPerUnit: number }
> = {
    CPU_USAGE: { label: "vCPU", unit: "vCPU·min", usdPerUnit: 20 / MINUTES_PER_30D_MONTH },
    MEMORY_USAGE_GB: { label: "Memory", unit: "GB·min", usdPerUnit: 10 / MINUTES_PER_30D_MONTH },
    DISK_USAGE_GB: { label: "Volume", unit: "GB·min", usdPerUnit: 0.15 / MINUTES_PER_30D_MONTH },
    NETWORK_TX_GB: { label: "Network egress", unit: "GB", usdPerUnit: 0.05 },
    NETWORK_RX_GB: { label: "Network ingress", unit: "GB", usdPerUnit: 0 },
};

interface CachedProjectMeta {
    fetched_at: string;
    plan: string | null;
    included_credit_usd: number | null;
    cycle_start: string | null;
    cycle_end: string | null;
    cycle_days: number;
    project_created_at: string | null;
}

interface CachedCoreSnapshot {
    fetched_at: string;
    available: boolean;
    error?: string;
    estimated_monthly_usd: number;
    current_cycle_usd: number;
    billing: RailwayBillingMeta;
    breakdown: RailwayCostBreakdownItem[];
    volume: RailwayVolumeStatus | null;
    latest_deployment: RailwayDeploymentInfo | null;
    deployments: RailwayDeploymentInfo[];
}

interface CachedMetricsSnapshot {
    fetched_at: string;
    metrics: RailwayMetricSeries[];
    error?: string;
}

interface MemoryCacheEntry<T> {
    value: T;
    expiresAt: number;
}

const metaMemoryCache = new Map<string, MemoryCacheEntry<CachedProjectMeta>>();
const coreMemoryCache = new Map<string, MemoryCacheEntry<CachedCoreSnapshot>>();
const metricsMemoryCache = new Map<string, MemoryCacheEntry<CachedMetricsSnapshot>>();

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

const DEFAULT_EDGE_CACHE_ORIGIN = "https://voicett.liria.me";

function edgeCacheRequest(namespace: string, cacheKey: string, _origin: string): Request {
    return new Request(
        `${DEFAULT_EDGE_CACHE_ORIGIN}/__internal-cache/railway-v5/${namespace}/${encodeURIComponent(cacheKey)}`,
    );
}

function setBoundedRailwayCache<T>(
    map: Map<string, MemoryCacheEntry<T>>,
    key: string,
    entry: MemoryCacheEntry<T>,
    nowMs: number,
): void {
    map.delete(key);
    map.set(key, entry);
    if (map.size <= MAX_RAILWAY_CACHE_ENTRIES) {
        return;
    }
    for (const [k, v] of map) {
        if (v.expiresAt <= nowMs) {
            map.delete(k);
        }
    }
    while (map.size > MAX_RAILWAY_CACHE_ENTRIES) {
        const oldest = map.keys().next().value;
        if (oldest === undefined) {
            break;
        }
        map.delete(oldest);
    }
}

function computeRemainingExpiry(
    fetchedAtIso: string | undefined,
    ttlMs: number,
    nowMs: number,
): number {
    if (!fetchedAtIso) {
        return nowMs + ttlMs;
    }
    const parsed = Date.parse(fetchedAtIso);
    if (!Number.isFinite(parsed)) {
        return nowMs + ttlMs;
    }
    return parsed + ttlMs;
}

function computeMetaExpiry(meta: CachedProjectMeta, nowMs: number): number {
    const ttlExpiry = computeRemainingExpiry(meta.fetched_at, RAILWAY_META_CACHE_TTL_MS, nowMs);
    if (meta.cycle_end) {
        const cycleEndMs = Date.parse(meta.cycle_end);
        // Auto-expire shortly after billing cycle rollover so new cycle boundaries apply promptly.
        if (Number.isFinite(cycleEndMs)) {
            return Math.min(ttlExpiry, cycleEndMs + 60_000);
        }
    }
    return ttlExpiry;
}

async function readCache<T extends { fetched_at: string }>(
    memMap: Map<string, MemoryCacheEntry<T>>,
    edgeCache: Cache | null,
    namespace: string,
    cacheKey: string,
    cacheOrigin: string,
    nowMs: number,
    computeExpiry: (value: T) => number = (v) =>
        computeRemainingExpiry(v.fetched_at, RAILWAY_CACHE_TTL_MS, nowMs),
): Promise<T | null> {
    const hit = memMap.get(cacheKey);
    if (hit && hit.expiresAt > nowMs) {
        return hit.value;
    }
    if (edgeCache) {
        try {
            const cachedRes = await edgeCache.match(
                edgeCacheRequest(namespace, cacheKey, cacheOrigin),
            );
            if (cachedRes) {
                const parsed = (await cachedRes.json()) as T;
                const expiresAt = computeExpiry(parsed);
                if (expiresAt > nowMs) {
                    setBoundedRailwayCache(
                        memMap,
                        cacheKey,
                        {
                            value: parsed,
                            expiresAt,
                        },
                        nowMs,
                    );
                    return parsed;
                }
            }
        } catch {
            // Fall through to live fetch on edge cache read errors.
        }
    }
    return null;
}

function writeCache<T>(
    memMap: Map<string, MemoryCacheEntry<T>>,
    edgeCache: Cache | null,
    namespace: string,
    cacheKey: string,
    cacheOrigin: string,
    value: T,
    expiresAt: number,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): void {
    setBoundedRailwayCache(
        memMap,
        cacheKey,
        {
            value,
            expiresAt,
        },
        nowMs,
    );
    if (edgeCache) {
        const maxAgeSeconds = Math.max(1, Math.floor((expiresAt - nowMs) / 1000));
        const putWork = edgeCache
            .put(
                edgeCacheRequest(namespace, cacheKey, cacheOrigin),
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

export function resetRailwayCacheForTest(): void {
    metaMemoryCache.clear();
    coreMemoryCache.clear();
    metricsMemoryCache.clear();
}

interface GraphQLResult {
    data?: Record<string, unknown>;
    errors?: Array<{ message?: string }>;
}

async function executeRailwayGraphQL(
    token: string,
    query: string,
    variables: Record<string, unknown>,
    fetchImpl: FetchLike,
): Promise<GraphQLResult> {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), RAILWAY_TIMEOUT_MS);
    try {
        const res = await fetchImpl(RAILWAY_GRAPHQL_ENDPOINT, {
            method: "POST",
            headers: {
                "Content-Type": "application/json",
                Accept: "application/json",
                Authorization: `Bearer ${token}`,
            },
            body: JSON.stringify({ query, variables }),
            signal: controller.signal,
        });
        if (!res.ok) {
            await res.body?.cancel().catch(() => undefined);
            throw new Error(`Railway GraphQL HTTP ${res.status}`);
        }
        const raw: unknown = await res.json();
        if (!isRecord(raw)) {
            throw new Error("Railway GraphQL returned non-object response");
        }
        const result: GraphQLResult = {};
        if (isRecord(raw.data)) {
            result.data = raw.data;
        }
        if (Array.isArray(raw.errors)) {
            result.errors = raw.errors
                .filter((item): item is Record<string, unknown> => isRecord(item))
                .map((item) => ({
                    message:
                        typeof item.message === "string"
                            ? item.message
                            : "unknown graphql error",
                }));
        }
        return result;
    } finally {
        clearTimeout(timer);
    }
}

function readNumber(val: unknown): number {
    return typeof val === "number" && Number.isFinite(val) ? val : 0;
}

function roundUsd(v: number): number {
    return Math.round(v * 10000) / 10000;
}

function resolvePlanCreditUsd(
    plan: string | null,
    planLimitRaw: unknown,
): number | null {
    if (isRecord(planLimitRaw)) {
        const explicit = readNumber(planLimitRaw.includedUsageDollars);
        if (explicit > 0) {
            return explicit;
        }
    }
    switch ((plan ?? "").toUpperCase()) {
        case "HOBBY":
            return 5;
        case "PRO":
            return 20;
        case "FREE":
            return 0;
        default:
            return null;
    }
}

export function parseProjectBillingMeta(
    projectRaw: unknown,
    fetchedAt: string,
): CachedProjectMeta | null {
    if (!isRecord(projectRaw)) {
        return null;
    }
    const createdAt =
        typeof projectRaw.createdAt === "string" && Number.isFinite(Date.parse(projectRaw.createdAt))
            ? projectRaw.createdAt
            : null;
    const workspace = isRecord(projectRaw.workspace) ? projectRaw.workspace : null;
    const plan =
        workspace && typeof workspace.plan === "string" && workspace.plan.trim().length > 0
            ? workspace.plan.trim().toUpperCase()
            : null;
    const customer = workspace && isRecord(workspace.customer) ? workspace.customer : null;
    const period = customer && isRecord(customer.billingPeriod) ? customer.billingPeriod : null;

    const cycleStart =
        period && typeof period.start === "string" && Number.isFinite(Date.parse(period.start))
            ? period.start
            : null;
    const cycleEnd =
        period && typeof period.end === "string" && Number.isFinite(Date.parse(period.end))
            ? period.end
            : null;

    let cycleDays = DEFAULT_CYCLE_DAYS;
    if (cycleStart && cycleEnd) {
        const diffDays = (Date.parse(cycleEnd) - Date.parse(cycleStart)) / DAY_MS;
        if (Number.isFinite(diffDays) && diffDays >= 27 && diffDays <= 32) {
            cycleDays = Math.round(diffDays * 100) / 100;
        }
    }

    return {
        fetched_at: fetchedAt,
        plan,
        included_credit_usd: resolvePlanCreditUsd(plan, workspace?.subscriptionPlanLimit),
        cycle_start: cycleStart,
        cycle_end: cycleEnd,
        cycle_days: cycleDays,
        project_created_at: createdAt,
    };
}

function parseUsageMap(raw: unknown): Map<string, number> {
    const map = new Map<string, number>();
    if (!Array.isArray(raw)) {
        return map;
    }
    for (const item of raw) {
        if (!isRecord(item) || typeof item.measurement !== "string") {
            continue;
        }
        const val = readNumber(item.value);
        map.set(item.measurement, (map.get(item.measurement) ?? 0) + val);
    }
    return map;
}

export interface RunRateBreakdownResult {
    estimatedMonthlyUsd: number;
    currentCycleUsd: number;
    cycleForecastUsd: number;
    observedHours: number;
    breakdown: RailwayCostBreakdownItem[];
}

/**
 * Computes a steady-state full-cycle monthly run-rate from rolling recent usage (up to 7 days,
 * clamped to project age when newly created) and exact billing cycle length.
 */
export function calculateRailwayRunRateBreakdown(params: {
    recentUsageRaw: unknown;
    cycleUsageRaw: unknown;
    nowMs: number;
    meta: CachedProjectMeta | null;
}): RunRateBreakdownResult {
    const cycleMap = parseUsageMap(params.cycleUsageRaw);
    const recentRawMap = parseUsageMap(params.recentUsageRaw);
    const hasRecent = recentRawMap.size > 0;
    const rateMap = hasRecent ? recentRawMap : cycleMap;

    const cycleDays = params.meta?.cycle_days ?? DEFAULT_CYCLE_DAYS;
    const cycleMs = cycleDays * DAY_MS;

    const projectCreatedMs = params.meta?.project_created_at
        ? Date.parse(params.meta.project_created_at)
        : Number.NaN;
    const cycleStartMs = params.meta?.cycle_start ? Date.parse(params.meta.cycle_start) : Number.NaN;
    const cycleEndMs = params.meta?.cycle_end ? Date.parse(params.meta.cycle_end) : Number.NaN;

    let effectiveStartMs: number;
    if (hasRecent) {
        const rollingStartMs = params.nowMs - ROLLING_RUN_RATE_WINDOW_MS;
        effectiveStartMs = Number.isFinite(projectCreatedMs)
            ? Math.max(rollingStartMs, projectCreatedMs)
            : rollingStartMs;
    } else if (Number.isFinite(cycleStartMs)) {
        effectiveStartMs = Number.isFinite(projectCreatedMs)
            ? Math.max(cycleStartMs, projectCreatedMs)
            : cycleStartMs;
    } else {
        const fallbackStartMs = params.nowMs - cycleMs;
        effectiveStartMs = Number.isFinite(projectCreatedMs)
            ? Math.max(fallbackStartMs, projectCreatedMs)
            : fallbackStartMs;
    }

    const rawElapsedMs = Math.max(0, params.nowMs - effectiveStartMs);
    const maxObservedWindowMs = hasRecent ? ROLLING_RUN_RATE_WINDOW_MS : cycleMs;
    const observedMs = Math.min(
        maxObservedWindowMs,
        Math.max(MIN_OBSERVED_WINDOW_MS, rawElapsedMs),
    );
    const runRateMultiplier = cycleMs / observedMs;

    const keys = new Set<string>([...USAGE_MEASUREMENTS, ...cycleMap.keys(), ...rateMap.keys()]);
    const breakdown: RailwayCostBreakdownItem[] = [];
    let estimatedMonthlyUsd = 0;
    let currentCycleUsd = 0;
    let recentPeriodUsd = 0;

    for (const measurement of keys) {
        const meta = RAILWAY_UNIT_META[measurement] ?? {
            label: measurement,
            unit: "",
            usdPerUnit: 0,
        };
        const currentVal = cycleMap.get(measurement) ?? 0;
        const rateVal = rateMap.get(measurement) ?? 0;
        const currentUsd = currentVal * meta.usdPerUnit;
        const recentUsd = rateVal * meta.usdPerUnit;
        const estMonthlyUsd = recentUsd * runRateMultiplier;

        currentCycleUsd += currentUsd;
        recentPeriodUsd += recentUsd;
        estimatedMonthlyUsd += estMonthlyUsd;

        breakdown.push({
            measurement,
            label: meta.label,
            estimated_usd: roundUsd(estMonthlyUsd),
            current_value: Math.round(currentVal * 100) / 100,
            unit: meta.unit,
        });
    }

    let cycleForecastUsd = estimatedMonthlyUsd;
    if (Number.isFinite(cycleEndMs) && cycleEndMs > params.nowMs) {
        const remainingMs = cycleEndMs - params.nowMs;
        cycleForecastUsd = currentCycleUsd + recentPeriodUsd * (remainingMs / observedMs);
    } else if (Number.isFinite(cycleEndMs) && cycleEndMs <= params.nowMs) {
        cycleForecastUsd = currentCycleUsd;
    }

    return {
        estimatedMonthlyUsd: roundUsd(estimatedMonthlyUsd),
        currentCycleUsd: roundUsd(currentCycleUsd),
        cycleForecastUsd: roundUsd(cycleForecastUsd),
        observedHours: Math.round((observedMs / 3_600_000) * 10) / 10,
        breakdown,
    };
}

/**
 * Downsamples dense time-series arrays into at most maxPoints buckets while preserving
 * bucket peak values so CPU/memory spikes stay clearly visible.
 */
export function downsampleRailwayPoints(
    points: readonly RailwayMetricPoint[],
    maxPoints = MAX_CHART_POINTS,
): RailwayMetricPoint[] {
    if (points.length <= maxPoints || maxPoints < 2) {
        return [...points];
    }
    const out: RailwayMetricPoint[] = [];
    const bucketSize = points.length / maxPoints;
    for (let i = 0; i < maxPoints; i++) {
        const start = Math.floor(i * bucketSize);
        const end = Math.min(points.length, Math.floor((i + 1) * bucketSize));
        let best = points[start];
        if (!best) {
            continue;
        }
        for (let j = start + 1; j < end; j++) {
            const candidate = points[j];
            if (candidate && candidate.value > best.value) {
                best = candidate;
            }
        }
        out.push(best);
    }
    return out;
}

export function parseRailwayMetrics(raw: unknown): RailwayMetricSeries[] {
    if (!Array.isArray(raw)) {
        return [];
    }
    const series: RailwayMetricSeries[] = [];
    for (const item of raw) {
        if (
            !isRecord(item) ||
            typeof item.measurement !== "string" ||
            !Array.isArray(item.values)
        ) {
            continue;
        }
        const points: RailwayMetricPoint[] = [];
        for (const pt of item.values) {
            if (!isRecord(pt)) {
                continue;
            }
            const ts = readNumber(pt.ts);
            const value = readNumber(pt.value);
            if (ts > 0) {
                points.push({ ts, value });
            }
        }
        points.sort((a, b) => a.ts - b.ts);
        series.push({
            measurement: item.measurement,
            points: downsampleRailwayPoints(points, MAX_CHART_POINTS),
        });
    }
    return series;
}

function parseVolumeInstance(raw: unknown): RailwayVolumeStatus | null {
    if (!isRecord(raw) || typeof raw.id !== "string") {
        return null;
    }
    const currentSizeMb = readNumber(raw.currentSizeMB);
    const sizeMb = readNumber(raw.sizeMB);
    const usageRatio = sizeMb > 0 ? Math.round((currentSizeMb / sizeMb) * 1000) / 1000 : 0;
    return {
        id: raw.id,
        current_size_mb: Math.round(currentSizeMb * 10) / 10,
        size_mb: Math.round(sizeMb * 10) / 10,
        usage_ratio: usageRatio,
    };
}

function parseDeployments(raw: unknown): RailwayDeploymentInfo[] {
    if (!isRecord(raw) || !Array.isArray(raw.edges) || raw.edges.length === 0) {
        return [];
    }
    const out: RailwayDeploymentInfo[] = [];
    for (const edge of raw.edges) {
        if (!isRecord(edge) || !isRecord(edge.node)) {
            continue;
        }
        const node = edge.node;
        if (typeof node.id !== "string" || typeof node.status !== "string") {
            continue;
        }
        out.push({
            id: node.id,
            status: node.status,
            created_at: typeof node.createdAt === "string" ? node.createdAt : "",
            region: typeof node.region === "string" ? node.region : undefined,
        });
    }
    return out;
}

const PROJECT_BILLING_META_QUERY = `
query RailwayProjectBillingMeta($projectId: String!) {
  project(id: $projectId) {
    createdAt
    workspace {
      plan
      subscriptionPlanLimit
      customer {
        billingPeriod {
          start
          end
        }
      }
    }
  }
}`;

/**
 * Consolidates current-cycle usage, rolling 7-day usage, volume, and deployment metadata
 * into a single Railway GraphQL query so core snapshots consume only 1 outbound connection.
 */
function buildConsolidatedCoreQuery(params: {
    projectId: string;
    recentStartDate: string;
    environmentId?: string;
    serviceId?: string;
    volumeId?: string;
}): { query: string; variables: Record<string, unknown> } {
    const varDecls = [
        "$projectId: String!",
        "$recentStartDate: DateTime!",
        "$measurements: [MetricMeasurement!]!",
    ];
    const fields = [
        `  recentUsage: usage(projectId: $projectId, startDate: $recentStartDate, measurements: $measurements) {
    measurement
    value
  }`,
        `  usage(projectId: $projectId, measurements: $measurements) {
    measurement
    value
  }`,
    ];
    const variables: Record<string, unknown> = {
        projectId: params.projectId,
        recentStartDate: params.recentStartDate,
        measurements: [...USAGE_MEASUREMENTS],
    };

    if (params.volumeId) {
        varDecls.push("$volumeId: String!");
        fields.push(`  volumeInstance(id: $volumeId) {
    id
    currentSizeMB
    sizeMB
  }`);
        variables.volumeId = params.volumeId;
    }

    if (params.environmentId && params.serviceId) {
        varDecls.push("$environmentId: String!", "$serviceId: String!");
        fields.push(`  deployments(first: 50, input: { projectId: $projectId, environmentId: $environmentId, serviceId: $serviceId }) {
    edges {
      node {
        id
        status
        createdAt
      }
    }
  }`);
        variables.environmentId = params.environmentId;
        variables.serviceId = params.serviceId;
    }

    const query = `query RailwayCoreSnapshot(${varDecls.join(", ")}) {\n${fields.join("\n")}\n}`;
    return { query, variables };
}

const METRICS_QUERY = `
query ServiceMetrics($environmentId: String!, $serviceId: String, $startDate: DateTime!, $sampleRateSeconds: Int, $measurements: [MetricMeasurement!]!) {
  metrics(environmentId: $environmentId, serviceId: $serviceId, startDate: $startDate, sampleRateSeconds: $sampleRateSeconds, measurements: $measurements) {
    measurement
    values {
      ts
      value
    }
  }
}`;

export function normalizeRailwayRange(raw: string | undefined): CostRange {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "1h":
            return "1h";
        case "6h":
            return "6h";
        case "3d":
            return "3d";
        case "7d":
            return "7d";
        case "30d":
            return "30d";
        default:
            return "24h";
    }
}

function windowMsForRange(range: CostRange): number {
    switch (range) {
        case "1h":
            return 3600 * 1000;
        case "6h":
            return 6 * 3600 * 1000;
        case "24h":
            return 24 * 3600 * 1000;
        case "3d":
            return 3 * 24 * 3600 * 1000;
        case "7d":
            return 7 * 24 * 3600 * 1000;
        case "30d":
            return 30 * 24 * 3600 * 1000;
    }
}

function sampleRateForRange(range: CostRange): number {
    switch (range) {
        case "1h":
            return 60; // 1-minute buckets (~60 pts)
        case "6h":
            return 300; // 5-minute buckets (~72 pts)
        case "24h":
            return 900; // 15-minute buckets (~96 pts)
        case "3d":
            return 1800; // 30-minute buckets (~144 pts)
        case "7d":
            return 3600; // 1-hour buckets (~168 pts)
        case "30d":
            return 14400; // 4-hour buckets (~180 pts)
    }
}

export async function fetchRailwayCostSnapshot(
    env: EnvRecord,
    options?: {
        range?: CostRange;
        includeMetrics?: boolean;
        refresh?: boolean;
        nowMs?: number;
        fetchImpl?: FetchLike;
        waitUntil?: (promise: Promise<unknown>) => void;
        cacheOrigin?: string;
    },
): Promise<RailwayCostSnapshot> {
    const range = options?.range ?? "24h";
    const includeMetrics = options?.includeMetrics !== false;
    const nowMs = options?.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();

    const token = readEnvString(env, "RAILWAY_API_TOKEN");
    const projectId = readEnvString(env, "RAILWAY_PROJECT_ID");
    const environmentId = readEnvString(env, "RAILWAY_ENVIRONMENT_ID");
    const serviceId = readEnvString(env, "RAILWAY_SERVICE_ID");
    const volumeId = readEnvString(env, "RAILWAY_VOLUME_ID");

    if (!token || !projectId) {
        return {
            configured: false,
            available: false,
            fetched_at: fetchedAt,
            cached: false,
            error: "RAILWAY_API_TOKEN and RAILWAY_PROJECT_ID are not configured.",
            range,
            estimated_monthly_usd: 0,
            current_cycle_usd: 0,
            breakdown: [],
            metrics: [],
            volume: null,
            latest_deployment: null,
            deployments: [],
        };
    }

    const coreKey = `${projectId}:${environmentId ?? ""}:${serviceId ?? ""}:${volumeId ?? ""}`;
    const metricsKey = `${coreKey}:${range}`;
    const cacheOrigin = options?.cacheOrigin ?? DEFAULT_EDGE_CACHE_ORIGIN;
    const edgeCache = options?.fetchImpl ? null : getEdgeCache();

    let cachedCore: CachedCoreSnapshot | null = null;
    let cachedMetrics: CachedMetricsSnapshot | null = null;
    if (!options?.refresh) {
        [cachedCore, cachedMetrics] = await Promise.all([
            readCache(coreMemoryCache, edgeCache, "core", coreKey, cacheOrigin, nowMs, (val) =>
                computeRemainingExpiry(
                    val.fetched_at,
                    val.error ? RAILWAY_DEGRADED_CACHE_TTL_MS : RAILWAY_CACHE_TTL_MS,
                    nowMs,
                ),
            ),
            includeMetrics
                ? readCache(
                      metricsMemoryCache,
                      edgeCache,
                      "metrics",
                      metricsKey,
                      cacheOrigin,
                      nowMs,
                      (val) =>
                          computeRemainingExpiry(
                              val.fetched_at,
                              val.error
                                  ? RAILWAY_DEGRADED_CACHE_TTL_MS
                                  : val.metrics.length > 0
                                    ? RAILWAY_CACHE_TTL_MS
                                    : RAILWAY_EMPTY_METRICS_TTL_MS,
                              nowMs,
                          ),
                  )
                : Promise.resolve(null),
        ]);
        if (cachedCore && (!includeMetrics || cachedMetrics)) {
            const metricsList = includeMetrics ? (cachedMetrics?.metrics ?? []) : [];
            return {
                configured: true,
                available: cachedCore.available || metricsList.length > 0,
                fetched_at:
                    (includeMetrics ? cachedMetrics?.fetched_at : undefined) ||
                    cachedCore.fetched_at,
                cached: true,
                error: cachedCore.error ?? (includeMetrics ? cachedMetrics?.error : undefined),
                range,
                estimated_monthly_usd: cachedCore.estimated_monthly_usd,
                current_cycle_usd: cachedCore.current_cycle_usd,
                billing: cachedCore.billing,
                breakdown: cachedCore.breakdown,
                metrics: metricsList,
                volume: cachedCore.volume,
                latest_deployment: cachedCore.latest_deployment,
                deployments: cachedCore.deployments ?? (cachedCore.latest_deployment ? [cachedCore.latest_deployment] : []),
            };
        }
    }

    const fetchImpl = options?.fetchImpl ?? fetch;

    const loadMeta = async (): Promise<CachedProjectMeta | null> => {
        if (!options?.refresh) {
            const hit = await readCache(
                metaMemoryCache,
                edgeCache,
                "meta",
                projectId,
                cacheOrigin,
                nowMs,
                (val) => computeMetaExpiry(val, nowMs),
            );
            if (hit) {
                return hit;
            }
        }

        const res = await executeRailwayGraphQL(
            token,
            PROJECT_BILLING_META_QUERY,
            { projectId },
            fetchImpl,
        ).catch(() => null);
        const parsed = parseProjectBillingMeta(res?.data?.project, fetchedAt);
        if (parsed) {
            const expiresAt = computeMetaExpiry(parsed, nowMs);
            writeCache(
                metaMemoryCache,
                edgeCache,
                "meta",
                projectId,
                cacheOrigin,
                parsed,
                expiresAt,
                nowMs,
                options?.waitUntil,
            );
        }
        return parsed;
    };

    const loadCore = async (): Promise<CachedCoreSnapshot> => {
        if (cachedCore) {
            return cachedCore;
        }
        const recentStartDate = new Date(nowMs - ROLLING_RUN_RATE_WINDOW_MS).toISOString();
        const { query, variables } = buildConsolidatedCoreQuery({
            projectId,
            recentStartDate,
            environmentId,
            serviceId,
            volumeId,
        });
        const coreErrors: string[] = [];
        const [res, meta] = await Promise.all([
            executeRailwayGraphQL(token, query, variables, fetchImpl).catch((err: unknown) => {
                console.warn("[railway-client] core GraphQL request failed", err);
                const httpMatch =
                    err instanceof Error ? /^Railway GraphQL HTTP (\d+)$/.exec(err.message) : null;
                coreErrors.push(
                    httpMatch
                        ? `Railway API returned HTTP ${httpMatch[1]}.`
                        : "Railway billing query failed.",
                );
                return null;
            }),
            loadMeta(),
        ]);
        if (res?.errors && res.errors.length > 0) {
            console.warn("[railway-client] core GraphQL errors", res.errors);
            const hasAuthErr = res.errors.some(
                (e) =>
                    typeof e.message === "string" &&
                    /\b(?:not authorized|unauthorized|forbidden)\b/i.test(e.message),
            );
            coreErrors.push(hasAuthErr ? "Not Authorized" : "Railway API returned an error.");
        }
        const parsedCost = calculateRailwayRunRateBreakdown({
            recentUsageRaw: res?.data?.recentUsage,
            cycleUsageRaw: res?.data?.usage,
            nowMs,
            meta,
        });
        const volume = parseVolumeInstance(res?.data?.volumeInstance);
        const deployments = parseDeployments(res?.data?.deployments);
        const latestDeployment = deployments[0] ?? null;
        const coreAvailable = Boolean(
            res?.data?.recentUsage || res?.data?.usage || volume || latestDeployment,
        );
        const billing: RailwayBillingMeta = {
            plan: meta?.plan ?? null,
            included_credit_usd: meta?.included_credit_usd ?? null,
            cycle_start: meta?.cycle_start ?? null,
            cycle_end: meta?.cycle_end ?? null,
            cycle_days: meta?.cycle_days ?? DEFAULT_CYCLE_DAYS,
            project_created_at: meta?.project_created_at ?? null,
            observed_hours: parsedCost.observedHours,
            cycle_forecast_usd: parsedCost.cycleForecastUsd,
        };
        const result: CachedCoreSnapshot = {
            fetched_at: fetchedAt,
            available: coreAvailable,
            error: coreErrors.length > 0 ? coreErrors[0] : undefined,
            estimated_monthly_usd: parsedCost.estimatedMonthlyUsd,
            current_cycle_usd: parsedCost.currentCycleUsd,
            billing,
            breakdown: parsedCost.breakdown,
            volume,
            latest_deployment: latestDeployment,
            deployments,
        };
        if (coreAvailable) {
            const coreTtlMs = result.error ? RAILWAY_DEGRADED_CACHE_TTL_MS : RAILWAY_CACHE_TTL_MS;
            writeCache(
                coreMemoryCache,
                edgeCache,
                "core",
                coreKey,
                cacheOrigin,
                result,
                nowMs + coreTtlMs,
                nowMs,
                options?.waitUntil,
            );
        }
        return result;
    };

    const loadMetrics = async (): Promise<CachedMetricsSnapshot> => {
        if (!includeMetrics) {
            return { fetched_at: fetchedAt, metrics: [] };
        }
        if (cachedMetrics) {
            return cachedMetrics;
        }
        const metricWindowMs = windowMsForRange(range);
        const metricStart = new Date(nowMs - metricWindowMs).toISOString();
        const sampleRateSeconds = sampleRateForRange(range);

        const metricsErrors: string[] = [];
        const metricsRes = environmentId
            ? await executeRailwayGraphQL(
                  token,
                  METRICS_QUERY,
                  {
                      environmentId,
                      serviceId,
                      startDate: metricStart,
                      sampleRateSeconds,
                      measurements: [...METRIC_MEASUREMENTS],
                  },
                  fetchImpl,
              ).catch((err: unknown) => {
                  console.warn("[railway-client] metrics GraphQL request failed", err);
                  const httpMatch =
                      err instanceof Error
                          ? /^Railway GraphQL HTTP (\d+)$/.exec(err.message)
                          : null;
                  metricsErrors.push(
                      httpMatch
                          ? `Railway metrics returned HTTP ${httpMatch[1]}.`
                          : "Railway metrics query failed.",
                  );
                  return null;
              })
            : null;
        if (metricsRes?.errors && metricsRes.errors.length > 0) {
            console.warn("[railway-client] metrics GraphQL errors", metricsRes.errors);
            const hasAuthErr = metricsRes.errors.some(
                (e) =>
                    typeof e.message === "string" &&
                    /\b(?:not authorized|unauthorized|forbidden)\b/i.test(e.message),
            );
            metricsErrors.push(
                hasAuthErr ? "Not Authorized" : "Railway metrics API returned an error.",
            );
        }
        const metrics = parseRailwayMetrics(metricsRes?.data?.metrics);
        const result: CachedMetricsSnapshot = {
            fetched_at: fetchedAt,
            metrics,
            error: metricsErrors.length > 0 ? metricsErrors[0] : undefined,
        };
        if (metrics.length > 0 || !environmentId || metricsErrors.length === 0) {
            const ttlMs =
                metricsErrors.length > 0
                    ? RAILWAY_DEGRADED_CACHE_TTL_MS
                    : metrics.length > 0 || !environmentId
                      ? RAILWAY_CACHE_TTL_MS
                      : RAILWAY_EMPTY_METRICS_TTL_MS;
            writeCache(
                metricsMemoryCache,
                edgeCache,
                "metrics",
                metricsKey,
                cacheOrigin,
                result,
                nowMs + ttlMs,
                nowMs,
                options?.waitUntil,
            );
        }
        return result;
    };

    const [core, metricsSnap] = await Promise.all([loadCore(), loadMetrics()]);

    return {
        configured: true,
        available: core.available || metricsSnap.metrics.length > 0,
        fetched_at: fetchedAt,
        cached: false,
        error: core.error ?? metricsSnap.error,
        range,
        estimated_monthly_usd: core.estimated_monthly_usd,
        current_cycle_usd: core.current_cycle_usd,
        billing: core.billing,
        breakdown: core.breakdown,
        metrics: metricsSnap.metrics,
        volume: core.volume,
        latest_deployment: core.latest_deployment,
        deployments: core.deployments,
    };
}
