import type { CloudflareCostSnapshot } from "../types/cloudflare";
import type { RailwayCostBreakdownItem, RailwayCostSnapshot } from "../types/railway";
import { formatUsd } from "./format";

export const RAILWAY_MONTHLY_USD_PER_VCPU = 20;
export const RAILWAY_MONTHLY_USD_PER_GB = 10;
export const RAILWAY_MONTHLY_USD_PER_VOLUME_GB = 0.15;

export interface CoreCostDriver {
    measurement: string;
    label: string;
    estimatedUsd: number;
    shareRatio: number;
    sharePct: number;
    shareLabel: string;
    color: string;
}

const CORE_DRIVER_COLORS: Readonly<Record<string, string>> = {
    MEMORY_USAGE_GB: "var(--chart-secondary)",
    CPU_USAGE: "var(--chart-1)",
    DISK_USAGE_GB: "var(--chart-2)",
    NETWORK_TX_GB: "var(--chart-3)",
};

export type MetricStatusDot = "online" | "warn" | "error" | "idle";

export interface BurnPaceSummary {
    daily24hUsd: number;
    daily7dUsd: number;
    valueText: string;
    meta: string;
    detail: string;
    statusDot: MetricStatusDot;
}

export interface QuotaCandidate {
    key: string;
    label: string;
    scope: "core" | "web";
    ratio: number;
}

export interface QuotaPeakSummary {
    peak: QuotaCandidate;
    coreCreditRatio: number | null;
    webPeak: QuotaCandidate | null;
    valueText: string;
    meta: string;
    detail: string;
    statusDot: MetricStatusDot;
}

const WEB_QUOTA_LABELS: Readonly<Record<string, string>> = {
    workers_requests: "Edge reqs",
    workers_cpu: "Edge CPU",
    d1_rows_read: "D1 reads",
    d1_rows_written: "D1 writes",
    d1_storage: "D1 storage",
};

const BASELINE_MIN_OBSERVED_HOURS = 48;
const SPIKE_WARN_RATIO = 0.5;
const SPIKE_ERROR_RATIO = 1.0;
const SPIKE_MIN_MONTHLY_DELTA_USD = 1.0;

export function formatQuotaPercent(ratio: number): string {
    if (!Number.isFinite(ratio) || ratio <= 0) {
        return "0%";
    }
    if (ratio < 0.01) {
        return "<1%";
    }
    return `${Math.round(ratio * 100)}%`;
}

export function quotaStatusDot(ratio: number): MetricStatusDot {
    if (!Number.isFinite(ratio) || ratio < 0.85) {
        return "online";
    }
    if (ratio >= 1) {
        return "error";
    }
    return "warn";
}

export function computeBurnPaceSummary(core: RailwayCostSnapshot | null): BurnPaceSummary | null {
    if (!core?.available) {
        return null;
    }
    const billing = core.billing;
    const cycleDays = billing?.cycle_days && billing.cycle_days > 0 ? billing.cycle_days : 30;
    const daily7dUsd =
        typeof billing?.daily_burn_7d_usd === "number" && Number.isFinite(billing.daily_burn_7d_usd)
            ? billing.daily_burn_7d_usd
            : core.metered_monthly_usd / cycleDays;
    const daily24hUsd =
        typeof billing?.daily_burn_24h_usd === "number" &&
        Number.isFinite(billing.daily_burn_24h_usd)
            ? billing.daily_burn_24h_usd
            : daily7dUsd;

    const observedHours = billing?.observed_hours ?? 0;
    const valueText = `${formatUsd(daily24hUsd)}/day`;
    const detail = `Core · 7d avg ${formatUsd(daily7dUsd)}/day`;

    if (observedHours < BASELINE_MIN_OBSERVED_HOURS) {
        return {
            daily24hUsd,
            daily7dUsd,
            valueText,
            meta: "Baseline building",
            detail,
            statusDot: "idle",
        };
    }

    const dailyDelta = daily24hUsd - daily7dUsd;
    const monthlyDelta = dailyDelta * cycleDays;
    const deltaRatio =
        daily7dUsd > 0 ? dailyDelta / daily7dUsd : daily24hUsd > 0 ? Number.POSITIVE_INFINITY : 0;

    if (deltaRatio >= SPIKE_ERROR_RATIO && monthlyDelta >= SPIKE_MIN_MONTHLY_DELTA_USD) {
        return {
            daily24hUsd,
            daily7dUsd,
            valueText,
            meta: Number.isFinite(deltaRatio)
                ? `+${Math.round(deltaRatio * 100)}% vs 7d`
                : "Spike vs 7d",
            detail,
            statusDot: "error",
        };
    }

    if (deltaRatio >= SPIKE_WARN_RATIO && monthlyDelta >= SPIKE_MIN_MONTHLY_DELTA_USD) {
        return {
            daily24hUsd,
            daily7dUsd,
            valueText,
            meta: `+${Math.round(deltaRatio * 100)}% vs 7d`,
            detail,
            statusDot: "warn",
        };
    }

    return {
        daily24hUsd,
        daily7dUsd,
        valueText,
        meta: "Steady",
        detail,
        statusDot: "online",
    };
}

export function computeQuotaPeakSummary(
    core: RailwayCostSnapshot | null,
    web: CloudflareCostSnapshot | null,
): QuotaPeakSummary | null {
    const candidates: QuotaCandidate[] = [];
    let coreCreditRatio: number | null = null;

    if (core?.available) {
        const credit = core.billing?.included_credit_usd ?? null;
        if (typeof credit === "number" && credit > 0) {
            coreCreditRatio = Math.max(0, core.metered_monthly_usd / credit);
            candidates.push({
                key: "core_credit",
                label: "Core credit",
                scope: "core",
                ratio: coreCreditRatio,
            });
        }
    }

    let webPeak: QuotaCandidate | null = null;
    if (web?.configured && web.available) {
        for (const row of web.breakdown) {
            if (typeof row.usage_ratio !== "number" || !Number.isFinite(row.usage_ratio)) {
                continue;
            }
            const candidate: QuotaCandidate = {
                key: row.key,
                label: WEB_QUOTA_LABELS[row.key] ?? row.label,
                scope: "web",
                ratio: Math.max(0, row.usage_ratio),
            };
            candidates.push(candidate);
            if (!webPeak || candidate.ratio > webPeak.ratio) {
                webPeak = candidate;
            }
        }
    }

    if (candidates.length === 0) {
        return null;
    }

    let peak = candidates[0]!;
    for (let i = 1; i < candidates.length; i++) {
        const c = candidates[i]!;
        if (c.ratio > peak.ratio) {
            peak = c;
        }
    }

    const detailParts: string[] = [];
    if (coreCreditRatio !== null) {
        detailParts.push(`Core credit ${formatQuotaPercent(coreCreditRatio)}`);
    }
    if (webPeak) {
        detailParts.push(`Web peak ${formatQuotaPercent(webPeak.ratio)}`);
    }

    return {
        peak,
        coreCreditRatio,
        webPeak,
        valueText: formatQuotaPercent(peak.ratio),
        meta: peak.label,
        detail: detailParts.join(" · "),
        statusDot: quotaStatusDot(peak.ratio),
    };
}

export function computeCoreCostDrivers(breakdown: readonly RailwayCostBreakdownItem[]): {
    totalUsd: number;
    drivers: CoreCostDriver[];
} {
    const positive = breakdown.filter(
        (row) => Number.isFinite(row.estimated_usd) && row.estimated_usd > 0,
    );
    const totalUsd = positive.reduce((sum, row) => sum + row.estimated_usd, 0);
    if (totalUsd <= 0) {
        return { totalUsd: 0, drivers: [] };
    }
    const sorted = [...positive].sort((a, b) => b.estimated_usd - a.estimated_usd);
    const rawPcts = sorted.map((row) => (row.estimated_usd / totalUsd) * 100);
    // Use largest-remainder allocation for >= 0.5% drivers so displayed integer shares sum cleanly to 100%,
    // while flagging tiny positive contributors (< 0.5%) as "<1%".
    const floored = rawPcts.map((p) => (p < 0.5 ? 0 : Math.floor(p)));
    const allocatedSum = floored.reduce((acc, n) => acc + n, 0);
    const remainderOrder = rawPcts
        .map((p, idx) => ({ idx, frac: p < 0.5 ? -1 : p - Math.floor(p) }))
        .filter((entry) => entry.frac >= 0)
        .sort((a, b) => b.frac - a.frac);
    let remaining = Math.max(0, 100 - allocatedSum);
    for (const entry of remainderOrder) {
        if (remaining <= 0) {
            break;
        }
        floored[entry.idx] = (floored[entry.idx] ?? 0) + 1;
        remaining--;
    }

    const drivers: CoreCostDriver[] = sorted.map((row, idx) => {
        const shareRatio = row.estimated_usd / totalUsd;
        const sharePct = floored[idx] ?? 0;
        const shareLabel = shareRatio > 0 && sharePct === 0 ? "<1%" : `${sharePct}%`;
        return {
            measurement: row.measurement,
            label: row.label,
            estimatedUsd: row.estimated_usd,
            shareRatio,
            sharePct,
            shareLabel,
            color: CORE_DRIVER_COLORS[row.measurement] ?? "var(--chart-3)",
        };
    });
    return { totalUsd, drivers };
}

const MS_PER_DAY = 86_400_000;
const CLOCK_SKEW_TOLERANCE_MS = 60_000;

/**
 * Counts deployments whose `created_at` falls within the trailing `windowDays`
 * ending at `referenceIso` (anchored to snapshot timestamps for SSR/hydration determinism).
 */
export function countRecentDeployments(
    deploys: readonly { created_at: string }[],
    referenceIso: string | undefined,
    windowDays = 30,
): number {
    if (deploys.length === 0 || !referenceIso || !Number.isFinite(windowDays) || windowDays <= 0) {
        return 0;
    }
    const refMs = Date.parse(referenceIso);
    if (!Number.isFinite(refMs)) {
        return 0;
    }
    const cutoff = refMs - windowDays * MS_PER_DAY;
    const upper = refMs + CLOCK_SKEW_TOLERANCE_MS;
    let count = 0;
    for (const d of deploys) {
        const ts = Date.parse(d.created_at);
        if (Number.isFinite(ts) && ts >= cutoff && ts <= upper) {
            count++;
        }
    }
    return count;
}
