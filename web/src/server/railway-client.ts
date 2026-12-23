import type {
    RailwayCostBreakdownItem,
    RailwayCostSnapshot,
    RailwayDeploymentInfo,
    RailwayMetricPoint,
    RailwayMetricSeries,
    RailwayVolumeStatus,
} from "../types/railway";
import { type EnvRecord, isRecord, readEnvString } from "./env";
import type { FetchLike } from "./voicett-client";

const RAILWAY_GRAPHQL_ENDPOINT = "https://backboard.railway.com/graphql/v2";
const RAILWAY_TIMEOUT_MS = 8000;
const RAILWAY_CACHE_TTL_MS = 120_000;

const USAGE_MEASUREMENTS = [
    "CPU_USAGE",
    "MEMORY_USAGE_GB",
    "DISK_USAGE_GB",
    "NETWORK_TX_GB",
] as const;

const METRIC_MEASUREMENTS = [
    "CPU_USAGE",
    "MEMORY_USAGE_GB",
    "DISK_USAGE_GB",
    "NETWORK_TX_GB",
] as const;

// Railway published Hobby/Pro metered rates (USD per usage unit returned by usage / estimatedUsage):
// 30-day month = 43,200 minutes
// CPU_USAGE: vCPU-min ($20/vCPU/mo = 20 / 43200)
// MEMORY_USAGE_GB: GB-min ($10/GB/mo = 10 / 43200)
// DISK_USAGE_GB: GB-min ($0.15/GB/mo = 0.15 / 43200)
// NETWORK_TX_GB: GB egress ($0.05/GB)
const MINUTES_PER_MONTH = 30 * 24 * 60;
const RAILWAY_UNIT_META: Record<
    string,
    { label: string; unit: string; usdPerUnit: number }
> = {
    CPU_USAGE: { label: "vCPU", unit: "vCPU·min", usdPerUnit: 20 / MINUTES_PER_MONTH },
    MEMORY_USAGE_GB: { label: "Memory", unit: "GB·min", usdPerUnit: 10 / MINUTES_PER_MONTH },
    DISK_USAGE_GB: { label: "Volume", unit: "GB·min", usdPerUnit: 0.15 / MINUTES_PER_MONTH },
    NETWORK_TX_GB: { label: "Network egress", unit: "GB", usdPerUnit: 0.05 },
    NETWORK_RX_GB: { label: "Network ingress", unit: "GB", usdPerUnit: 0 },
};

interface MemoryCacheEntry {
    snapshot: RailwayCostSnapshot;
    expiresAt: number;
}

const memoryCache = new Map<string, MemoryCacheEntry>();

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

function edgeCacheRequest(cacheKey: string): Request {
    return new Request(`https://voicett-cache.internal/railway/${encodeURIComponent(cacheKey)}`);
}

export function resetRailwayCacheForTest(): void {
    memoryCache.clear();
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
                    message: typeof item.message === "string" ? item.message : "unknown graphql error",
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

export function parseRailwayBreakdown(
    estimatedRaw: unknown,
    usageRaw: unknown,
): {
    estimatedMonthlyUsd: number;
    currentCycleUsd: number;
    breakdown: RailwayCostBreakdownItem[];
} {
    const estMap = new Map<string, number>();
    if (Array.isArray(estimatedRaw)) {
        for (const item of estimatedRaw) {
            if (!isRecord(item) || typeof item.measurement !== "string") {
                continue;
            }
            const val = readNumber(item.estimatedValue);
            estMap.set(item.measurement, (estMap.get(item.measurement) ?? 0) + val);
        }
    }

    const usageMap = new Map<string, number>();
    if (Array.isArray(usageRaw)) {
        for (const item of usageRaw) {
            if (!isRecord(item) || typeof item.measurement !== "string") {
                continue;
            }
            const val = readNumber(item.value);
            usageMap.set(item.measurement, (usageMap.get(item.measurement) ?? 0) + val);
        }
    }

    const keys = new Set<string>([...USAGE_MEASUREMENTS, ...estMap.keys(), ...usageMap.keys()]);
    const breakdown: RailwayCostBreakdownItem[] = [];
    let estimatedMonthlyUsd = 0;
    let currentCycleUsd = 0;

    for (const measurement of keys) {
        const meta = RAILWAY_UNIT_META[measurement] ?? {
            label: measurement,
            unit: "",
            usdPerUnit: 0,
        };
        const estUnits = estMap.get(measurement) ?? 0;
        const estUsd = estUnits * meta.usdPerUnit;
        const currentVal = usageMap.get(measurement) ?? 0;
        estimatedMonthlyUsd += estUsd;
        currentCycleUsd += currentVal * meta.usdPerUnit;
        breakdown.push({
            measurement,
            label: meta.label,
            estimated_usd: roundUsd(estUsd),
            current_value: Math.round(currentVal * 100) / 100,
            unit: meta.unit,
        });
    }

    return {
        estimatedMonthlyUsd: roundUsd(estimatedMonthlyUsd),
        currentCycleUsd: roundUsd(currentCycleUsd),
        breakdown,
    };
}

export function parseRailwayMetrics(raw: unknown): RailwayMetricSeries[] {
    if (!Array.isArray(raw)) {
        return [];
    }
    const series: RailwayMetricSeries[] = [];
    for (const item of raw) {
        if (!isRecord(item) || typeof item.measurement !== "string" || !Array.isArray(item.values)) {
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
            points,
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

function parseLatestDeployment(raw: unknown): RailwayDeploymentInfo | null {
    if (!isRecord(raw) || !Array.isArray(raw.edges) || raw.edges.length === 0) {
        return null;
    }
    const first = raw.edges[0];
    if (!isRecord(first) || !isRecord(first.node)) {
        return null;
    }
    const node = first.node;
    if (typeof node.id !== "string" || typeof node.status !== "string") {
        return null;
    }
    return {
        id: node.id,
        status: node.status,
        created_at: typeof node.createdAt === "string" ? node.createdAt : "",
        region: typeof node.region === "string" ? node.region : undefined,
    };
}

const ESTIMATED_USAGE_QUERY = `
query EstimatedProjectUsage($projectId: String!, $measurements: [MetricMeasurement!]!) {
  estimatedUsage(projectId: $projectId, measurements: $measurements) {
    measurement
    estimatedValue
    projectId
  }
}`;

const CURRENT_USAGE_QUERY = `
query CurrentProjectUsage($projectId: String!, $measurements: [MetricMeasurement!]!) {
  usage(projectId: $projectId, measurements: $measurements) {
    measurement
    value
  }
}`;

const METRICS_QUERY = `
query ServiceMetrics($environmentId: String!, $serviceId: String, $startDate: DateTime!, $measurements: [MetricMeasurement!]!) {
  metrics(environmentId: $environmentId, serviceId: $serviceId, startDate: $startDate, measurements: $measurements) {
    measurement
    values {
      ts
      value
    }
  }
}`;

const VOLUME_QUERY = `
query VolumeInstanceStatus($volumeId: String!) {
  volumeInstance(id: $volumeId) {
    id
    currentSizeMB
    sizeMB
  }
}`;

const DEPLOYMENT_QUERY = `
query LatestDeployment($projectId: String!, $environmentId: String!, $serviceId: String!) {
  deployments(first: 1, input: { projectId: $projectId, environmentId: $environmentId, serviceId: $serviceId }) {
    edges {
      node {
        id
        status
        createdAt
      }
    }
  }
}`;

export function normalizeRailwayRange(raw: string | undefined): "24h" | "7d" {
    return (raw ?? "").trim().toLowerCase() === "7d" ? "7d" : "24h";
}

export async function fetchRailwayCostSnapshot(
    env: EnvRecord,
    options?: {
        range?: "24h" | "7d";
        refresh?: boolean;
        nowMs?: number;
        fetchImpl?: FetchLike;
    },
): Promise<RailwayCostSnapshot> {
    const range = options?.range ?? "24h";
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
        };
    }

    const cacheKey = `${projectId}:${environmentId ?? ""}:${serviceId ?? ""}:${range}`;
    const edgeCache = options?.fetchImpl ? null : getEdgeCache();
    if (!options?.refresh) {
        const hit = memoryCache.get(cacheKey);
        if (hit && hit.expiresAt > nowMs) {
            return { ...hit.snapshot, cached: true };
        }
        if (edgeCache) {
            try {
                const cachedRes = await edgeCache.match(edgeCacheRequest(cacheKey));
                if (cachedRes) {
                    const cachedSnap = (await cachedRes.json()) as RailwayCostSnapshot;
                    memoryCache.set(cacheKey, {
                        snapshot: cachedSnap,
                        expiresAt: nowMs + RAILWAY_CACHE_TTL_MS,
                    });
                    return { ...cachedSnap, cached: true };
                }
            } catch {
                // Fall through to live Railway fetch if edge cache read fails.
            }
        }
    }

    const fetchImpl = options?.fetchImpl ?? fetch;
    const metricWindowMs = range === "7d" ? 7 * 24 * 3600 * 1000 : 24 * 3600 * 1000;
    const metricStart = new Date(nowMs - metricWindowMs).toISOString();

    const errors: string[] = [];

    const [estRes, usageRes, metricsRes, volumeRes, deployRes] = await Promise.all([
        executeRailwayGraphQL(
            token,
            ESTIMATED_USAGE_QUERY,
            { projectId, measurements: [...USAGE_MEASUREMENTS] },
            fetchImpl,
        ).catch((err: unknown) => {
            errors.push(err instanceof Error ? err.message : "estimatedUsage failed");
            return null;
        }),
        executeRailwayGraphQL(
            token,
            CURRENT_USAGE_QUERY,
            { projectId, measurements: [...USAGE_MEASUREMENTS] },
            fetchImpl,
        ).catch((err: unknown) => {
            errors.push(err instanceof Error ? err.message : "usage failed");
            return null;
        }),
        environmentId
            ? executeRailwayGraphQL(
                  token,
                  METRICS_QUERY,
                  {
                      environmentId,
                      serviceId,
                      startDate: metricStart,
                      measurements: [...METRIC_MEASUREMENTS],
                  },
                  fetchImpl,
              ).catch((err: unknown) => {
                  errors.push(err instanceof Error ? err.message : "metrics failed");
                  return null;
              })
            : Promise.resolve(null),
        volumeId
            ? executeRailwayGraphQL(token, VOLUME_QUERY, { volumeId }, fetchImpl).catch(
                  (err: unknown) => {
                      errors.push(err instanceof Error ? err.message : "volumeInstance failed");
                      return null;
                  },
              )
            : Promise.resolve(null),
        environmentId && serviceId
            ? executeRailwayGraphQL(
                  token,
                  DEPLOYMENT_QUERY,
                  { projectId, environmentId, serviceId },
                  fetchImpl,
              ).catch((err: unknown) => {
                  errors.push(err instanceof Error ? err.message : "deployments failed");
                  return null;
              })
            : Promise.resolve(null),
    ]);

    for (const res of [estRes, usageRes, metricsRes, volumeRes, deployRes]) {
        if (res?.errors && res.errors.length > 0) {
            for (const e of res.errors) {
                if (e.message) {
                    errors.push(e.message);
                }
            }
        }
    }

    const parsedCost = parseRailwayBreakdown(
        estRes?.data?.estimatedUsage,
        usageRes?.data?.usage,
    );
    const metrics = parseRailwayMetrics(metricsRes?.data?.metrics);
    const volume = parseVolumeInstance(volumeRes?.data?.volumeInstance);
    const latestDeployment = parseLatestDeployment(deployRes?.data?.deployments);

    const anySucceeded = Boolean(
        estRes?.data?.estimatedUsage ||
            usageRes?.data?.usage ||
            metrics.length > 0 ||
            volume ||
            latestDeployment,
    );

    const snapshot: RailwayCostSnapshot = {
        configured: true,
        available: anySucceeded,
        fetched_at: fetchedAt,
        cached: false,
        error: errors.length > 0 ? errors[0] : undefined,
        range,
        estimated_monthly_usd: parsedCost.estimatedMonthlyUsd,
        current_cycle_usd: parsedCost.currentCycleUsd,
        breakdown: parsedCost.breakdown,
        metrics,
        volume,
        latest_deployment: latestDeployment,
    };

    if (anySucceeded) {
        memoryCache.set(cacheKey, {
            snapshot,
            expiresAt: nowMs + RAILWAY_CACHE_TTL_MS,
        });
        if (edgeCache) {
            try {
                await edgeCache.put(
                    edgeCacheRequest(cacheKey),
                    new Response(JSON.stringify(snapshot), {
                        headers: {
                            "Content-Type": "application/json",
                            "Cache-Control": `public, max-age=${Math.floor(RAILWAY_CACHE_TTL_MS / 1000)}`,
                        },
                    }),
                );
            } catch {
                // Ignore edge cache write failures.
            }
        }
    }

    return snapshot;
}
