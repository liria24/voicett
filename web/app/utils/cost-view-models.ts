import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type {
    ChartKpiItem,
    ChartPointHighlight,
    ChartReferenceLine,
    ChartSeries,
    ChartTooltipNote,
    ChartVerticalMarker,
    StackedBarSeries,
} from "~~/shared/types/dashboard";
import type { CostRange, RailwayCostSnapshot } from "~~/shared/types/railway";
import { formatPointValue } from "~~/shared/utils/chart-format";
import {
    computeCoreChartInsights,
    computeWebChartInsights,
    formatMemoryAmountFromGb,
} from "~~/shared/utils/chart-insights";
import {
    alignCloudflareMetricSeries,
    mergeDualMetricSeries,
    projectEventsToChartMarkers,
} from "~~/shared/utils/chart-markers";
import { formatQuotaPercent } from "~~/shared/utils/cost-summary";
import type { MetricStatusDot } from "~~/shared/utils/cost-summary";
import {
    formatCalendarDayUtc,
    formatCompactNumber,
    formatCycleRange,
    formatDateTime,
    formatNumber,
    formatPercent,
    formatRailwayPlan,
    formatRunRateWindow,
    formatShortTime,
    formatUsd,
} from "~~/shared/utils/format";

export type CoreChartMode = "resource" | "cost";

export const NON_LIVE_RAILWAY_DEPLOY_STATUSES = new Set([
    "FAILED",
    "CRASHED",
    "SKIPPED",
    "QUEUED",
    "WAITING",
]);

export interface CostStatSummary {
    value: string;
    meta?: string;
    detail: string;
    statusDot?: MetricStatusDot;
}

export interface CoreCostChartModel {
    title: string;
    subtitle: string;
    labels: string[];
    tooltipLabels: string[];
    series: ChartSeries[];
    rightUnit?: string;
    leftAxisPrefix?: string;
    kpis: readonly ChartKpiItem[];
    referenceLines: readonly ChartReferenceLine[];
    tooltipFootnotes: readonly (readonly ChartTooltipNote[] | null)[];
    deployMarkers: ChartVerticalMarker[];
    pending: boolean;
}

export interface DailyCostChartModel {
    subtitle: string;
    creditPaceLabel: string | null;
    labels: string[];
    tooltipLabels: string[];
    series: StackedBarSeries[];
    kpis: readonly ChartKpiItem[];
    tooltipFootnotes: readonly (readonly ChartTooltipNote[] | null)[];
    pending: boolean;
}

export interface WebCostChartModel {
    subtitle: string;
    labels: string[];
    tooltipLabels: string[];
    series: ChartSeries[];
    kpis: readonly ChartKpiItem[];
    errorHighlights: readonly ChartPointHighlight[];
    extraLegendBadge: { label: string; dotColor: string; yAxis?: "left" | "right" } | null;
    tooltipFootnotes: readonly (readonly ChartTooltipNote[] | null)[];
    deployMarkers: ChartVerticalMarker[];
    pending: boolean;
}

export function getLiveRailwayDeployments(core: RailwayCostSnapshot | null) {
    const list = core?.deployments ?? (core?.latest_deployment ? [core.latest_deployment] : []);
    return list.filter((d) => !NON_LIVE_RAILWAY_DEPLOY_STATUSES.has(d.status.toUpperCase()));
}

export function getWebDeployments(web: CloudflareCostSnapshot | null) {
    return web?.deployments ?? (web?.latest_deployment ? [web.latest_deployment] : []);
}

export function buildMonthlyBillSummary(
    core: RailwayCostSnapshot | null,
    web: CloudflareCostSnapshot | null,
): CostStatSummary {
    const coreUsd = core?.available ? core.estimated_monthly_usd : null;
    const webUsd = web?.configured && web.available ? web.estimated_monthly_usd : null;
    const combinedMonthlyUsd =
        coreUsd === null && webUsd === null ? null : (coreUsd ?? 0) + (webUsd ?? 0);
    const totalOverage =
        (core?.available ? core.overage_monthly_usd : 0) +
        (web?.configured && web.available ? web.overage_monthly_usd : 0);

    const coreAvail = Boolean(core?.available);
    const webAvail = Boolean(web?.configured && web.available);
    const meta =
        coreAvail && webAvail
            ? "Core + Web"
            : webAvail
              ? "Web"
              : formatRailwayPlan(core?.billing?.plan);

    const overageSuffix = totalOverage > 0 ? ` · +${formatUsd(totalOverage)} overage` : "";
    let detail = "Monthly run-rate";
    if (coreUsd !== null && webUsd !== null) {
        detail = `Core ${formatUsd(coreUsd)} · Web ${formatUsd(webUsd)}${overageSuffix}`;
    } else if (coreUsd !== null) {
        detail = `Core ${formatRunRateWindow(core?.billing?.observed_hours)}${overageSuffix}`;
    } else if (webUsd !== null) {
        detail = `Web ${web!.plan === "paid" ? "Paid" : "Free"}${overageSuffix}`;
    }

    return {
        value: combinedMonthlyUsd !== null ? formatUsd(combinedMonthlyUsd) : "-",
        meta,
        detail,
        statusDot: combinedMonthlyUsd === null ? undefined : totalOverage > 0 ? "error" : "online",
    };
}

export function buildCoreUsageSummary(
    core: RailwayCostSnapshot | null,
    timeZone: string,
): CostStatSummary {
    const billing = core?.billing;
    const cycleRange =
        formatCycleRange(billing?.cycle_start, billing?.cycle_end, timeZone) ??
        "Current billing cycle";

    if (!core?.available) {
        return {
            value: "-",
            detail: cycleRange,
        };
    }

    const credit = billing?.included_credit_usd ?? null;
    const hasCredit = typeof credit === "number" && credit > 0;
    const meta = hasCredit
        ? `${formatQuotaPercent(core.metered_monthly_usd / credit)} of $${credit} credit`
        : billing?.cycle_end
          ? `Est. ${formatUsd(billing.metered_cycle_forecast_usd)}`
          : undefined;

    let statusDot: MetricStatusDot = "online";
    if (hasCredit) {
        const ratio = core.metered_monthly_usd / credit;
        if (ratio >= 1) {
            statusDot = "error";
        } else if (ratio >= 0.85) {
            statusDot = "warn";
        }
    }

    const detail =
        hasCredit && core.overage_monthly_usd > 0
            ? `${cycleRange} · +${formatUsd(core.overage_monthly_usd)} overage`
            : `${cycleRange} · ${formatUsd(core.metered_cycle_usd)} cycle`;

    return {
        value: `${formatUsd(core.metered_monthly_usd)}/mo`,
        meta,
        detail,
        statusDot,
    };
}

export function buildCoreSectionMeta(core: RailwayCostSnapshot | null): string {
    const parts: string[] = [];
    if (core?.available) {
        parts.push(
            `${formatUsd(core.estimated_monthly_usd)}/mo billed`,
            `${formatUsd(core.metered_monthly_usd)} metered`,
        );
    }
    const planLabel = formatRailwayPlan(core?.billing?.plan);
    if (planLabel) {
        parts.push(planLabel);
    }
    if (core?.billing) {
        parts.push(formatRunRateWindow(core.billing.observed_hours));
    }
    return parts.join(" · ");
}

export function buildWebSectionMeta(web: CloudflareCostSnapshot | null): string {
    if (!web?.configured) {
        return "Edge · D1 · 1m cron";
    }
    if (!web.available) {
        return web.plan === "paid" ? "Paid" : "Free tier";
    }
    const planInfo =
        web.plan === "paid" ? `Paid · ${formatUsd(web.base_plan_usd)}/mo base` : "Free tier";
    return `${formatUsd(web.estimated_monthly_usd)}/mo billed · ${planInfo}`;
}

export function buildCoreCostChartModel(params: {
    core: RailwayCostSnapshot | null;
    activeRange: RailwayCostSnapshot | null;
    range: CostRange;
    mode: CoreChartMode;
    timeZone: string;
    timeZoneLabel: string;
    pending: boolean;
}): CoreCostChartModel {
    const { core, activeRange, range, mode, timeZone, timeZoneLabel, pending } = params;
    const cpuPoints = activeRange?.metrics.find((m) => m.measurement === "CPU_USAGE")?.points ?? [];
    const memPoints =
        activeRange?.metrics.find((m) => m.measurement === "MEMORY_USAGE_GB")?.points ?? [];
    const merged = mergeDualMetricSeries(cpuPoints, memPoints);
    const ins = computeCoreChartInsights(merged, core?.billing?.cycle_days ?? 30);

    const labels = merged.timestamps.map((ts) => formatShortTime(ts, range, timeZone));
    const tooltipLabels = merged.timestamps.map((ts) =>
        formatDateTime(new Date(ts * 1000).toISOString(), timeZone),
    );

    const deployMarkers = projectEventsToChartMarkers(
        merged.timestamps,
        getLiveRailwayDeployments(core).map((d) => ({
            id: d.id,
            createdAt: d.created_at,
            label: "Deployed",
            detail: formatDateTime(d.created_at, timeZone),
        })),
    );

    const isCostMode = mode === "cost";
    const series: ChartSeries[] = isCostMode
        ? [
              {
                  id: "total_usd",
                  label: "Total ($/mo)",
                  color: "var(--chart-1)",
                  values: ins.totalUsdMoValues,
                  yAxis: "left",
                  unit: "/mo",
                  unitPrefix: "$",
              },
              {
                  id: "mem_usd",
                  label: "Memory ($/mo)",
                  color: "var(--chart-secondary)",
                  values: ins.memUsdMoValues,
                  yAxis: "left",
                  unit: "/mo",
                  unitPrefix: "$",
              },
              {
                  id: "cpu_usd",
                  label: "CPU ($/mo)",
                  color: "var(--chart-2)",
                  values: ins.cpuUsdMoValues,
                  yAxis: "left",
                  unit: "/mo",
                  unitPrefix: "$",
                  dashed: true,
                  fill: false,
              },
          ]
        : [
              {
                  id: "cpu",
                  label: "CPU (vCPU)",
                  color: "var(--chart-1)",
                  values: merged.leftValues,
                  yAxis: "left",
                  unit: "vCPU",
              },
              {
                  id: "memory",
                  label: `Memory (${ins.memoryUnit})`,
                  color: "var(--chart-secondary)",
                  values: ins.memoryDisplayValues,
                  yAxis: "right",
                  unit: ins.memoryUnit,
              },
          ];

    const kpis: ChartKpiItem[] = [];
    if (ins.hasData) {
        if (isCostMode) {
            kpis.push(
                {
                    id: "avg_pace",
                    label: "Avg run-rate",
                    value: ins.avgTotalUsdMo !== null ? `${formatUsd(ins.avgTotalUsdMo)}/mo` : "-",
                    sub:
                        ins.peakTotalUsdMo !== null
                            ? `peak ${formatUsd(ins.peakTotalUsdMo)}`
                            : undefined,
                    dotColor: "var(--chart-1)",
                },
                {
                    id: "mem_cost",
                    label: "Memory cost",
                    value: ins.avgMemUsdMo !== null ? `${formatUsd(ins.avgMemUsdMo)}/mo` : "-",
                    sub: ins.memCostSharePct !== null ? `(${ins.memCostSharePct}%)` : undefined,
                    dotColor: "var(--chart-secondary)",
                },
                {
                    id: "cpu_cost",
                    label: "CPU cost",
                    value: ins.avgCpuUsdMo !== null ? `${formatUsd(ins.avgCpuUsdMo)}/mo` : "-",
                    sub: ins.cpuCostSharePct !== null ? `(${ins.cpuCostSharePct}%)` : undefined,
                    dotColor: "var(--chart-2)",
                },
            );
        } else {
            kpis.push(
                {
                    id: "cpu_avg",
                    label: "CPU avg / peak",
                    value: ins.avgCpu !== null ? formatPointValue(ins.avgCpu) : "-",
                    sub:
                        ins.peakCpu !== null
                            ? `/ ${formatPointValue(ins.peakCpu, "vCPU")}`
                            : "vCPU",
                    dotColor: "var(--chart-1)",
                },
                {
                    id: "mem_avg",
                    label: "Memory avg / peak",
                    value:
                        ins.avgMemGb !== null
                            ? formatMemoryAmountFromGb(ins.avgMemGb, ins.memoryUnit)
                            : "-",
                    sub:
                        ins.peakMemGb !== null
                            ? `/ ${formatMemoryAmountFromGb(ins.peakMemGb, ins.memoryUnit)}`
                            : undefined,
                    dotColor: "var(--chart-secondary)",
                },
            );
            if (ins.avgTotalUsdMo !== null) {
                kpis.push({
                    id: "window_pace",
                    label: "Est. compute pace",
                    value: `~${formatUsd(ins.avgTotalUsdMo)}/mo`,
                    sub:
                        ins.memCostSharePct !== null && ins.cpuCostSharePct !== null
                            ? `(${ins.memCostSharePct}% Mem · ${ins.cpuCostSharePct}% CPU)`
                            : undefined,
                });
            }
        }
    }

    const credit = core?.billing?.included_credit_usd ?? null;
    const referenceLines: ChartReferenceLine[] =
        isCostMode && typeof credit === "number" && Number.isFinite(credit) && credit > 0
            ? [
                  {
                      id: "included-credit",
                      value: credit,
                      label: `${formatUsd(credit)} included credit pace`,
                      color: "var(--chart-warn)",
                      labelColor: "var(--chart-warn-text)",
                  },
              ]
            : [];

    const tooltipFootnotes: Array<readonly ChartTooltipNote[] | null> = [];
    for (let i = 0; i < merged.timestamps.length; i++) {
        const cpu = merged.leftValues[i] ?? null;
        const memGb = merged.rightValues[i] ?? null;
        const cpuUsd = ins.cpuUsdMoValues[i] ?? null;
        const memUsd = ins.memUsdMoValues[i] ?? null;
        const totalUsd = ins.totalUsdMoValues[i] ?? null;
        if (isCostMode) {
            const parts: string[] = [];
            if (cpu !== null) {
                parts.push(`CPU ${formatPointValue(cpu, "vCPU")}`);
            }
            if (memGb !== null) {
                parts.push(`Mem ${formatMemoryAmountFromGb(memGb, ins.memoryUnit)}`);
            }
            tooltipFootnotes.push(parts.length > 0 ? [{ value: parts.join(" · ") }] : null);
        } else if (totalUsd === null) {
            tooltipFootnotes.push(null);
        } else {
            const split: string[] = [];
            if (memUsd !== null) {
                split.push(`Mem ${formatUsd(memUsd)}`);
            }
            if (cpuUsd !== null) {
                split.push(`CPU ${formatUsd(cpuUsd)}`);
            }
            const suffix = split.length > 0 ? ` (${split.join(" · ")})` : "";
            tooltipFootnotes.push([{ value: `Est. pace ~${formatUsd(totalUsd)}/mo${suffix}` }]);
        }
    }

    return {
        title: isCostMode ? "Estimated compute pace" : "CPU & Memory",
        subtitle: `${range} · ${timeZoneLabel}`,
        labels,
        tooltipLabels,
        series,
        rightUnit: isCostMode ? undefined : ins.memoryUnit,
        leftAxisPrefix: isCostMode ? "$" : undefined,
        kpis,
        referenceLines,
        tooltipFootnotes,
        deployMarkers,
        pending,
    };
}

export function buildWebCostChartModel(params: {
    web: CloudflareCostSnapshot | null;
    activeRange: CloudflareCostSnapshot | null;
    range: CostRange;
    timeZone: string;
    timeZoneLabel: string;
    pending: boolean;
}): WebCostChartModel {
    const { web, activeRange, range, timeZone, timeZoneLabel, pending } = params;
    const aligned = alignCloudflareMetricSeries(activeRange?.metrics ?? []);
    const ins = computeWebChartInsights(aligned, range);

    const labels = aligned.timestamps.map((ts) =>
        formatShortTime(ts, range, range === "30d" ? "UTC" : timeZone),
    );
    const tooltipLabels = aligned.timestamps.map((ts) => {
        const iso = new Date(ts * 1000).toISOString();
        return range === "30d"
            ? `${formatCalendarDayUtc(iso.slice(0, 10))} (UTC)`
            : formatDateTime(iso, timeZone);
    });

    const series: ChartSeries[] = [
        {
            id: "requests",
            label: "Requests",
            color: "var(--chart-1)",
            values: aligned.requests,
            yAxis: "left",
            unit: "reqs",
        },
        {
            id: "cpu_p50",
            label: "CPU P50 (ms)",
            color: "var(--chart-secondary)",
            values: aligned.cpuP50Ms,
            yAxis: "right",
            unit: "ms",
        },
    ];
    if (ins.hasP99) {
        series.push({
            id: "cpu_p99",
            label: "CPU P99 (ms)",
            color: "var(--chart-secondary)",
            values: aligned.cpuP99Ms,
            yAxis: "right",
            unit: "ms",
            dashed: true,
            fill: false,
        });
    }

    const tailPeakMs = ins.hasP99 ? ins.peakCpuP99Ms : ins.peakCpuP50Ms;
    const kpis: ChartKpiItem[] = ins.hasData
        ? [
              {
                  id: "requests",
                  label: "Requests",
                  value: formatCompactNumber(ins.totalRequests),
                  sub: `Peak ${formatNumber(ins.peakRequests)}${ins.slotUnitSuffix}`,
                  dotColor: "var(--chart-1)",
              },
              {
                  id: "cpu_p50",
                  label: ins.hasP99 ? "CPU P50 / P99" : "CPU P50 avg / peak",
                  value: ins.avgCpuP50Ms !== null ? `${ins.avgCpuP50Ms.toFixed(1)} ms` : "-",
                  sub: tailPeakMs !== null ? `/ ${tailPeakMs.toFixed(1)} ms peak` : undefined,
                  dotColor: "var(--chart-secondary)",
              },
              {
                  id: "errors",
                  label: "Errors",
                  value: formatNumber(ins.totalErrors),
                  sub: ins.totalRequests > 0 ? `(${formatPercent(ins.errorRate, 2)})` : undefined,
                  dotColor: ins.totalErrors > 0 ? "var(--chart-err)" : "var(--chart-hit)",
                  tone: ins.totalErrors > 0 ? "error" : "default",
              },
          ]
        : [];

    const errorHighlights: ChartPointHighlight[] = [];
    const tooltipFootnotes: Array<readonly ChartTooltipNote[] | null> = aligned.errors.map(
        (err, i) => {
            if (typeof err !== "number" || err <= 0) {
                return null;
            }
            const req = aligned.requests[i];
            errorHighlights.push({
                id: `web-err-${i}`,
                x: i,
                y: typeof req === "number" && Number.isFinite(req) ? req : 0,
                color: "var(--chart-err)",
                yAxis: "left",
            });
            const rateText =
                typeof req === "number" && req > 0 ? ` (${formatPercent(err / req, 2)})` : "";
            return [
                {
                    label: "Errors",
                    value: `${formatNumber(err)}${rateText}`,
                    dotColor: "var(--chart-err)",
                    tone: "error",
                },
            ];
        },
    );

    const extraLegendBadge =
        ins.totalErrors > 0
            ? {
                  label: `Errors (${formatNumber(ins.totalErrors)})`,
                  dotColor: "var(--chart-err)",
                  yAxis: "left" as const,
              }
            : null;

    const deployMarkers = projectEventsToChartMarkers(
        aligned.timestamps,
        getWebDeployments(web).map((d) => ({
            id: d.id,
            createdAt: d.created_at,
            label: d.triggered_by === "secret" ? "Secret updated" : "Deployed",
            detail: formatDateTime(d.created_at, timeZone),
        })),
    );

    return {
        subtitle: range === "30d" ? "30d · UTC" : `${range} · ${timeZoneLabel}`,
        labels,
        tooltipLabels,
        series,
        kpis,
        errorHighlights,
        extraLegendBadge,
        tooltipFootnotes,
        deployMarkers,
        pending,
    };
}

export function buildDailyCostChartModel(params: {
    core: RailwayCostSnapshot | null;
    pending: boolean;
}): DailyCostChartModel {
    const { core, pending } = params;
    const items = core?.daily_costs ?? [];
    const credit = core?.billing?.included_credit_usd ?? null;
    const cycleDays =
        core?.billing?.cycle_days && core.billing.cycle_days > 0 ? core.billing.cycle_days : 30;
    const dailyCreditPace =
        typeof credit === "number" && Number.isFinite(credit) && credit > 0
            ? credit / cycleDays
            : null;
    const creditPaceLabel =
        dailyCreditPace !== null ? `Included credit pace ${formatUsd(dailyCreditPace)}/day` : null;

    if (items.length === 0) {
        return {
            subtitle: "30d · UTC · Core metered",
            creditPaceLabel,
            labels: [],
            tooltipLabels: [],
            series: [],
            kpis: [],
            tooltipFootnotes: [],
            pending,
        };
    }

    const fetchedDayUtc = core?.fetched_at ? core.fetched_at.slice(0, 10) : null;
    const labels: string[] = [];
    const tooltipLabels: string[] = [];
    const cpuValues: number[] = [];
    const memoryValues: number[] = [];
    const diskValues: number[] = [];
    const egressValues: number[] = [];
    const tooltipFootnotes: Array<readonly ChartTooltipNote[] | null> = [];

    let total30d = 0;
    let activeDays = 0;
    let peakIndex = -1;
    let peakTotal = 0;

    for (let i = 0; i < items.length; i++) {
        const item = items[i]!;
        const dayMs = Date.parse(`${item.day}T00:00:00Z`);
        const shortDay = Number.isFinite(dayMs)
            ? formatShortTime(Math.floor(dayMs / 1000), "30d", "UTC")
            : item.day;
        const isToday = i === items.length - 1 && fetchedDayUtc === item.day;

        labels.push(shortDay);
        tooltipLabels.push(`${formatCalendarDayUtc(item.day)} (UTC)${isToday ? " · Today" : ""}`);

        const cpu = Math.max(0, item.cpu_usd);
        const mem = Math.max(0, item.memory_usd);
        const disk = Math.max(0, item.disk_usd);
        const egress = Math.max(0, item.egress_usd);
        const total = Math.max(0, item.total_usd);

        cpuValues.push(cpu);
        memoryValues.push(mem);
        diskValues.push(disk);
        egressValues.push(egress);

        total30d += total;
        if (total > 0) {
            activeDays += 1;
        }
        if (total > peakTotal) {
            peakTotal = total;
            peakIndex = i;
        }

        if (total <= 0) {
            tooltipFootnotes.push(isToday ? [{ value: "In progress" }] : null);
        } else {
            const parts: string[] = [];
            let tone: ChartTooltipNote["tone"];
            if (isToday) {
                parts.push("In progress");
            }
            if (dailyCreditPace !== null && dailyCreditPace > 0) {
                const ratio = total / dailyCreditPace;
                parts.push(
                    `${formatQuotaPercent(ratio)} of ${formatUsd(dailyCreditPace)}/day credit pace`,
                );
                if (ratio >= 1) {
                    tone = "error";
                } else if (ratio >= 0.85) {
                    tone = "warn";
                }
            }
            tooltipFootnotes.push(parts.length > 0 ? [{ value: parts.join(" · "), tone }] : null);
        }
    }

    const avgDaily = activeDays > 0 ? total30d / activeDays : 0;
    const series: StackedBarSeries[] = [
        { id: "cpu", label: "vCPU", color: "var(--chart-1)", values: cpuValues },
        { id: "memory", label: "Memory", color: "var(--chart-secondary)", values: memoryValues },
        { id: "disk", label: "Volume", color: "var(--chart-2)", values: diskValues },
        { id: "egress", label: "Network egress", color: "var(--chart-3)", values: egressValues },
    ];

    let peakSub: string | undefined;
    if (peakIndex >= 0 && peakTotal > 0) {
        const peakItem = items[peakIndex]!;
        const peakShortDay = labels[peakIndex] ?? peakItem.day;
        const drivers: Array<{ label: string; value: number }> = [
            { label: "vCPU", value: peakItem.cpu_usd },
            { label: "Memory", value: peakItem.memory_usd },
            { label: "Volume", value: peakItem.disk_usd },
            { label: "Egress", value: peakItem.egress_usd },
        ];
        drivers.sort((a, b) => b.value - a.value);
        const topDriver = drivers[0];
        if (topDriver && topDriver.value > 0) {
            const topShare = Math.round((topDriver.value / peakTotal) * 100);
            peakSub = `${peakShortDay} · ${topShare}% ${topDriver.label}`;
        } else {
            peakSub = peakShortDay;
        }
    }

    const totalSub =
        activeDays > 0 && activeDays < items.length
            ? `${activeDays} active ${activeDays === 1 ? "day" : "days"}`
            : typeof credit === "number" && credit > 0
              ? `${formatQuotaPercent(total30d / credit)} of $${credit} credit`
              : undefined;

    const avgSub =
        dailyCreditPace !== null && dailyCreditPace > 0
            ? `${formatQuotaPercent(avgDaily / dailyCreditPace)} of ${formatUsd(dailyCreditPace)}/day credit`
            : activeDays > 0 && activeDays < items.length
              ? "active days avg"
              : undefined;

    const kpis: ChartKpiItem[] = [
        {
            id: "daily_total",
            label: "30d metered",
            value: formatUsd(total30d),
            sub: totalSub,
        },
        {
            id: "daily_avg",
            label: "Daily avg",
            value: `${formatUsd(avgDaily)}/day`,
            sub: avgSub,
        },
        {
            id: "daily_peak",
            label: "Peak day",
            value: peakTotal > 0 ? formatUsd(peakTotal) : "-",
            sub: peakSub,
        },
    ];

    return {
        subtitle: "30d · UTC · Core metered",
        creditPaceLabel,
        labels,
        tooltipLabels,
        series,
        kpis,
        tooltipFootnotes,
        pending,
    };
}
