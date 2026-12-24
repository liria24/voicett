import type { CloudflareCostSnapshot } from "../types/cloudflare";
import type { RailwayCostSnapshot } from "../types/railway";
import { formatUsd } from "./format";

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
