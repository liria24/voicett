import type {
    CostRange,
    RailwayCostBreakdownItem,
    RailwayDeploymentInfo,
    RailwayMetricPoint,
    RailwayMetricSeries,
    RailwayVolumeStatus,
} from "../../../shared/types/railway";
import {
    RAILWAY_MONTHLY_USD_PER_GB,
    RAILWAY_MONTHLY_USD_PER_VCPU,
    RAILWAY_MONTHLY_USD_PER_VOLUME_GB,
} from "../../../shared/utils/cost-summary";
import { isRecord } from "../env";

export const ROLLING_RUN_RATE_WINDOW_MS = 7 * 24 * 3600 * 1000;
export const BURN_24H_WINDOW_MS = 24 * 3600 * 1000;
const MIN_OBSERVED_WINDOW_MS = 15 * 60 * 1000;
export const DEFAULT_CYCLE_DAYS = 30;
const DAY_MS = 24 * 3600 * 1000;
const MAX_CHART_POINTS = 180;

export const USAGE_MEASUREMENTS = [
    "CPU_USAGE",
    "MEMORY_USAGE_GB",
    "DISK_USAGE_GB",
    "NETWORK_TX_GB",
] as const;

// Only request the two series actually plotted on the Cost dashboard.
export const METRIC_MEASUREMENTS = ["CPU_USAGE", "MEMORY_USAGE_GB"] as const;

// Railway published Hobby/Pro container metered rates (USD per usage unit returned by `usage`):
// 30-day baseline = 43,200 minutes
const MINUTES_PER_30D_MONTH = 30 * 24 * 60;
const RAILWAY_UNIT_META: Record<string, { label: string; unit: string; usdPerUnit: number }> = {
    CPU_USAGE: {
        label: "vCPU",
        unit: "vCPU·min",
        usdPerUnit: RAILWAY_MONTHLY_USD_PER_VCPU / MINUTES_PER_30D_MONTH,
    },
    MEMORY_USAGE_GB: {
        label: "Memory",
        unit: "GB·min",
        usdPerUnit: RAILWAY_MONTHLY_USD_PER_GB / MINUTES_PER_30D_MONTH,
    },
    DISK_USAGE_GB: {
        label: "Volume",
        unit: "GB·min",
        usdPerUnit: RAILWAY_MONTHLY_USD_PER_VOLUME_GB / MINUTES_PER_30D_MONTH,
    },
    NETWORK_TX_GB: { label: "Network egress", unit: "GB", usdPerUnit: 0.05 },
    NETWORK_RX_GB: { label: "Network ingress", unit: "GB", usdPerUnit: 0 },
};

export interface CachedProjectMeta {
    fetched_at: string;
    plan: string | null;
    base_plan_usd: number;
    included_credit_usd: number | null;
    cycle_start: string | null;
    cycle_end: string | null;
    cycle_days: number;
    project_created_at: string | null;
}

export interface RunRateBreakdownResult {
    basePlanUsd: number;
    meteredMonthlyUsd: number;
    meteredCycleUsd: number;
    overageMonthlyUsd: number;
    overageCycleUsd: number;
    estimatedMonthlyUsd: number;
    currentCycleUsd: number;
    cycleForecastUsd: number;
    meteredCycleForecastUsd: number;
    observedHours: number;
    metered24hUsd?: number;
    dailyBurn24hUsd?: number;
    dailyBurn7dUsd: number;
    observed24hHours?: number;
    breakdown: RailwayCostBreakdownItem[];
}

function readNumber(val: unknown): number {
    return typeof val === "number" && Number.isFinite(val) ? val : 0;
}

function roundUsd(v: number): number {
    return Math.round(v * 10000) / 10000;
}

function resolvePlanBaseUsd(plan: string | null): number {
    switch ((plan ?? "").toUpperCase()) {
        case "HOBBY":
            return 5;
        case "PRO":
            return 20;
        default:
            return 0;
    }
}

function resolvePlanCreditUsd(plan: string | null, planLimitRaw: unknown): number | null {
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
        typeof projectRaw.createdAt === "string" &&
        Number.isFinite(Date.parse(projectRaw.createdAt))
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
        base_plan_usd: resolvePlanBaseUsd(plan),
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

/**
 * Computes a steady-state full-cycle monthly run-rate from rolling recent usage (up to 7 days,
 * clamped to project age when newly created) and exact billing cycle length.
 */
export function calculateRailwayRunRateBreakdown(params: {
    recentUsageRaw: unknown;
    recent24hUsageRaw?: unknown;
    cycleUsageRaw: unknown;
    nowMs: number;
    meta: CachedProjectMeta | null;
}): RunRateBreakdownResult {
    const cycleMap = parseUsageMap(params.cycleUsageRaw);
    const recentRawMap = parseUsageMap(params.recentUsageRaw);
    const recent24hMap = parseUsageMap(params.recent24hUsageRaw);
    const hasRecent = recentRawMap.size > 0;
    const hasRecent24h = recent24hMap.size > 0 || Array.isArray(params.recent24hUsageRaw);
    const rateMap = hasRecent ? recentRawMap : cycleMap;

    const cycleDays = params.meta?.cycle_days ?? DEFAULT_CYCLE_DAYS;
    const cycleMs = cycleDays * DAY_MS;

    const projectCreatedMs = params.meta?.project_created_at
        ? Date.parse(params.meta.project_created_at)
        : Number.NaN;
    const cycleStartMs = params.meta?.cycle_start
        ? Date.parse(params.meta.cycle_start)
        : Number.NaN;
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

    let meteredCycleForecastUsd = estimatedMonthlyUsd;
    if (Number.isFinite(cycleEndMs) && cycleEndMs > params.nowMs) {
        const remainingMs = cycleEndMs - params.nowMs;
        meteredCycleForecastUsd = currentCycleUsd + recentPeriodUsd * (remainingMs / observedMs);
    } else if (Number.isFinite(cycleEndMs) && cycleEndMs <= params.nowMs) {
        meteredCycleForecastUsd = currentCycleUsd;
    }

    const basePlanUsd = params.meta?.base_plan_usd ?? 0;
    const includedCreditUsd = Math.max(0, params.meta?.included_credit_usd ?? 0);
    const meteredMonthlyUsd = roundUsd(estimatedMonthlyUsd);
    const meteredCycleUsd = roundUsd(currentCycleUsd);
    const roundedMeteredForecast = roundUsd(meteredCycleForecastUsd);
    const overageMonthlyUsd = roundUsd(Math.max(0, meteredMonthlyUsd - includedCreditUsd));
    const overageCycleUsd = roundUsd(Math.max(0, meteredCycleUsd - includedCreditUsd));
    const overageForecastUsd = roundUsd(Math.max(0, roundedMeteredForecast - includedCreditUsd));
    const dailyBurn7dUsd = roundUsd(cycleDays > 0 ? meteredMonthlyUsd / cycleDays : 0);

    let metered24hUsd: number | undefined;
    let dailyBurn24hUsd: number | undefined;
    let observed24hHours: number | undefined;
    if (hasRecent24h) {
        let raw24hUsd = 0;
        for (const [measurement, val] of recent24hMap.entries()) {
            const unitMeta = RAILWAY_UNIT_META[measurement];
            if (unitMeta) {
                raw24hUsd += val * unitMeta.usdPerUnit;
            }
        }
        const rolling24hStartMs = params.nowMs - BURN_24H_WINDOW_MS;
        const effective24hStartMs = Number.isFinite(projectCreatedMs)
            ? Math.max(rolling24hStartMs, projectCreatedMs)
            : rolling24hStartMs;
        const raw24hElapsedMs = Math.max(0, params.nowMs - effective24hStartMs);
        const observed24hMs = Math.min(
            BURN_24H_WINDOW_MS,
            Math.max(MIN_OBSERVED_WINDOW_MS, raw24hElapsedMs),
        );
        metered24hUsd = roundUsd(raw24hUsd);
        dailyBurn24hUsd = roundUsd(raw24hUsd * (DAY_MS / observed24hMs));
        observed24hHours = Math.round((observed24hMs / 3_600_000) * 10) / 10;
    }

    return {
        basePlanUsd,
        meteredMonthlyUsd,
        meteredCycleUsd,
        overageMonthlyUsd,
        overageCycleUsd,
        estimatedMonthlyUsd: roundUsd(basePlanUsd + overageMonthlyUsd),
        currentCycleUsd: roundUsd(basePlanUsd + overageCycleUsd),
        cycleForecastUsd: roundUsd(basePlanUsd + overageForecastUsd),
        meteredCycleForecastUsd: roundedMeteredForecast,
        observedHours: Math.round((observedMs / 3_600_000) * 10) / 10,
        ...(metered24hUsd !== undefined ? { metered24hUsd } : {}),
        ...(dailyBurn24hUsd !== undefined ? { dailyBurn24hUsd } : {}),
        dailyBurn7dUsd,
        ...(observed24hHours !== undefined ? { observed24hHours } : {}),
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

export function parseVolumeInstance(raw: unknown): RailwayVolumeStatus | null {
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

export function parseDeployments(raw: unknown): RailwayDeploymentInfo[] {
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
        });
    }
    return out;
}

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

export function windowMsForRange(range: CostRange): number {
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

export function sampleRateForRange(range: CostRange): number {
    switch (range) {
        case "1h":
            return 60;
        case "6h":
            return 300;
        case "24h":
            return 900;
        case "3d":
            return 1800;
        case "7d":
            return 3600;
        case "30d":
            return 14400;
    }
}
