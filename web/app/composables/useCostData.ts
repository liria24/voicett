import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type {
    ChartKpiItem,
    ChartPointHighlight,
    ChartReferenceLine,
    ChartSeries,
    ChartTooltipNote,
    ChartVerticalMarker,
    SegmentedOption,
} from "~~/shared/types/dashboard";
import { COST_RANGES } from "~~/shared/types/railway";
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
import {
    computeBurnPaceSummary,
    computeCoreCostDrivers,
    computeQuotaPeakSummary,
    formatQuotaPercent,
} from "~~/shared/utils/cost-summary";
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

import { adminClientCache } from "~/utils/admin-cache";

const COST_CACHE_TTL_MS = 120_000;
const NON_LIVE_RAILWAY_DEPLOY_STATUSES = new Set([
    "FAILED",
    "CRASHED",
    "SKIPPED",
    "QUEUED",
    "WAITING",
]);

export type CoreChartMode = "resource" | "cost";

export const COST_RANGE_OPTIONS: readonly SegmentedOption<CostRange>[] = [
    { value: "1h", label: "1h" },
    { value: "6h", label: "6h" },
    { value: "24h", label: "24h" },
    { value: "3d", label: "3d" },
    { value: "7d", label: "7d" },
    { value: "30d", label: "30d" },
];

export const CORE_CHART_MODE_OPTIONS: readonly SegmentedOption<CoreChartMode>[] = [
    { value: "resource", label: "CPU & Memory" },
    { value: "cost", label: "Est. $/mo pace" },
];

interface PrefetchResult {
    core: RailwayCostSnapshot | null;
    web: CloudflareCostSnapshot | null;
    aborted: boolean;
}

interface InFlightPrefetch {
    range: CostRange;
    controller: AbortController;
    promise: Promise<PrefetchResult>;
}

function buildInitialRangeMap<T>(
    getter: (range: CostRange) => T | null,
): Partial<Record<CostRange, T>> {
    const out: Partial<Record<CostRange, T>> = {};
    for (const r of COST_RANGES) {
        const val = getter(r);
        if (val) {
            out[r] = val;
        }
    }
    return out;
}

export function useCostData() {
    const selectedRange = ref<CostRange>("24h");
    const coreChartMode = ref<CoreChartMode>("resource");
    const errorMessage = ref<string | null>(null);
    const { handleAuthFailure, handleFetchError } = useAdminAuth();
    const { timeZone, timeZoneLabel } = useAdminTimeZone();
    const fetchTask = useAbortableTask();

    const railwayByRange = shallowRef<Partial<Record<CostRange, RailwayCostSnapshot>>>(
        buildInitialRangeMap((r) => adminClientCache.getRailway(r)),
    );
    const cloudflareByRange = shallowRef<Partial<Record<CostRange, CloudflareCostSnapshot>>>(
        buildInitialRangeMap((r) => adminClientCache.getCloudflare(r)),
    );
    const railwaySummary = shallowRef<RailwayCostSnapshot | null>(
        adminClientCache.getRailwaySummary(),
    );
    const cloudflareSummary = shallowRef<CloudflareCostSnapshot | null>(
        adminClientCache.getCloudflareSummary(),
    );
    const coreAttempted = ref<boolean>(railwaySummary.value !== null);
    const webAttempted = ref<boolean>(cloudflareSummary.value !== null);

    let prefetchController: AbortController | null = null;
    let inFlightPrefetch: InFlightPrefetch | null = null;

    function storeCoreSnapshot(snap: RailwayCostSnapshot): void {
        adminClientCache.setRailway(snap.range, snap);
        railwaySummary.value = snap;
        railwayByRange.value = {
            ...railwayByRange.value,
            [snap.range]: snap,
        };
    }

    function storeWebSnapshot(snap: CloudflareCostSnapshot): void {
        adminClientCache.setCloudflare(snap.range, snap);
        cloudflareSummary.value = snap;
        cloudflareByRange.value = {
            ...cloudflareByRange.value,
            [snap.range]: snap,
        };
    }

    function handleRangeHover(range: CostRange): void {
        if (range !== selectedRange.value) {
            void prefetchRange(range);
        }
    }

    function prefetchRange(range: CostRange): Promise<PrefetchResult> {
        const coreFresh =
            Boolean(railwayByRange.value[range]) &&
            adminClientCache.isRailwayFresh(range, COST_CACHE_TTL_MS);
        const webFresh =
            Boolean(cloudflareByRange.value[range]) &&
            adminClientCache.isCloudflareFresh(range, COST_CACHE_TTL_MS);

        if (coreFresh && webFresh) {
            return Promise.resolve({
                core: railwayByRange.value[range] ?? null,
                web: cloudflareByRange.value[range] ?? null,
                aborted: false,
            });
        }
        if (inFlightPrefetch && inFlightPrefetch.range === range) {
            return inFlightPrefetch.promise;
        }

        prefetchController?.abort();
        const controller = new AbortController();
        prefetchController = controller;

        const workPromise: Promise<PrefetchResult> = (async () => {
            try {
                const [rwRes, cfRes] = await Promise.all([
                    coreFresh
                        ? Promise.resolve(null)
                        : fetch(`/api/admin/railway?range=${range}&refresh=0`, {
                              signal: controller.signal,
                          }),
                    webFresh
                        ? Promise.resolve(null)
                        : fetch(`/api/admin/cloudflare?range=${range}&refresh=0`, {
                              signal: controller.signal,
                          }),
                ]);
                if (controller.signal.aborted) {
                    return { core: null, web: null, aborted: true };
                }
                let coreSnap: RailwayCostSnapshot | null = railwayByRange.value[range] ?? null;
                let webSnap: CloudflareCostSnapshot | null = cloudflareByRange.value[range] ?? null;

                if (rwRes && !handleAuthFailure(rwRes) && rwRes.ok && !controller.signal.aborted) {
                    const data = (await rwRes.json()) as RailwayCostSnapshot;
                    if (!controller.signal.aborted && data.range === range) {
                        storeCoreSnapshot(data);
                        coreSnap = data;
                    }
                }
                if (cfRes && !handleAuthFailure(cfRes) && cfRes.ok && !controller.signal.aborted) {
                    const data = (await cfRes.json()) as CloudflareCostSnapshot;
                    if (!controller.signal.aborted && data.range === range) {
                        storeWebSnapshot(data);
                        webSnap = data;
                    }
                }
                return { core: coreSnap, web: webSnap, aborted: controller.signal.aborted };
            } catch {
                return { core: null, web: null, aborted: controller.signal.aborted };
            }
        })();

        inFlightPrefetch = { range, controller, promise: workPromise };
        void workPromise.finally(() => {
            if (inFlightPrefetch?.promise === workPromise) {
                inFlightPrefetch = null;
            }
            if (prefetchController === controller) {
                prefetchController = null;
            }
        });
        return workPromise;
    }

    async function selectRange(range: CostRange): Promise<void> {
        selectedRange.value = range;
        errorMessage.value = null;

        const coreFresh =
            Boolean(railwayByRange.value[range]) &&
            adminClientCache.isRailwayFresh(range, COST_CACHE_TTL_MS);
        const webFresh =
            Boolean(cloudflareByRange.value[range]) &&
            adminClientCache.isCloudflareFresh(range, COST_CACHE_TTL_MS);

        if (coreFresh && webFresh) {
            fetchTask.abort();
            return;
        }

        if (inFlightPrefetch && inFlightPrefetch.range === range) {
            const adopted = inFlightPrefetch;
            inFlightPrefetch = null;
            if (prefetchController === adopted.controller) {
                prefetchController = null;
            }

            await fetchTask.run(async ({ signal, isCurrent }) => {
                const onTaskAbort = (): void => {
                    adopted.controller.abort();
                };
                signal.addEventListener("abort", onTaskAbort, { once: true });
                try {
                    const prefetched = await adopted.promise;
                    if (!isCurrent() || signal.aborted || prefetched.aborted) {
                        return;
                    }
                    if (!prefetched.core && !railwayByRange.value[range]) {
                        errorMessage.value = "Failed to load cost metrics for this range.";
                    }
                } finally {
                    signal.removeEventListener("abort", onTaskAbort);
                }
            });
            return;
        }

        await fetchTask.run(async ({ signal, isCurrent }) => {
            try {
                const [rwRes, cfRes] = await Promise.all([
                    coreFresh
                        ? Promise.resolve(null)
                        : fetch(`/api/admin/railway?range=${range}&refresh=0`, { signal }),
                    webFresh
                        ? Promise.resolve(null)
                        : fetch(`/api/admin/cloudflare?range=${range}&refresh=0`, { signal }),
                ]);
                for (const res of [rwRes, cfRes]) {
                    if (res && handleAuthFailure(res)) {
                        return;
                    }
                }
                if (!isCurrent() || signal.aborted) {
                    return;
                }
                if (rwRes && !rwRes.ok) {
                    errorMessage.value = "Failed to load Core metrics for this range.";
                } else if (rwRes && rwRes.ok) {
                    const data = (await rwRes.json()) as RailwayCostSnapshot;
                    if (isCurrent() && !signal.aborted && data.range === range) {
                        storeCoreSnapshot(data);
                    }
                }
                if (cfRes && cfRes.ok) {
                    const data = (await cfRes.json()) as CloudflareCostSnapshot;
                    if (isCurrent() && !signal.aborted && data.range === range) {
                        storeWebSnapshot(data);
                    }
                }
            } catch {
                if (isCurrent() && !signal.aborted) {
                    errorMessage.value = "Failed to load cost metrics for this range.";
                }
            }
        });
    }

    async function loadInitial(): Promise<void> {
        const range = selectedRange.value;
        const coreFresh =
            Boolean(railwayByRange.value[range]) &&
            adminClientCache.isRailwayFresh(range, COST_CACHE_TTL_MS);
        const webFresh =
            Boolean(cloudflareByRange.value[range]) &&
            adminClientCache.isCloudflareFresh(range, COST_CACHE_TTL_MS);

        if (coreFresh && webFresh) {
            coreAttempted.value = true;
            webAttempted.value = true;
            return;
        }

        await fetchTask.run(async ({ isCurrent }) => {
            try {
                let authRedirected = false;
                let failedCore = false;
                const [rwData, cfData] = await Promise.all([
                    coreFresh
                        ? Promise.resolve(null)
                        : adminClientCache
                              .dedup(`railway:${range}`, async () => {
                                  const res = await fetch(
                                      `/api/admin/railway?range=${range}&refresh=0`,
                                  );
                                  if (handleAuthFailure(res)) {
                                      authRedirected = true;
                                      return null;
                                  }
                                  if (!res.ok) {
                                      throw new Error(`HTTP ${res.status}`);
                                  }
                                  const data = (await res.json()) as RailwayCostSnapshot;
                                  if (data.range === range) {
                                      adminClientCache.setRailway(range, data);
                                  }
                                  return data;
                              })
                              .catch((err: unknown) => {
                                  if (handleFetchError(err)) {
                                      authRedirected = true;
                                  } else {
                                      failedCore = true;
                                  }
                                  return null;
                              }),
                    webFresh
                        ? Promise.resolve(null)
                        : adminClientCache
                              .dedup(`cloudflare:${range}`, async () => {
                                  const res = await fetch(
                                      `/api/admin/cloudflare?range=${range}&refresh=0`,
                                  );
                                  if (handleAuthFailure(res)) {
                                      authRedirected = true;
                                      return null;
                                  }
                                  if (!res.ok) {
                                      throw new Error(`HTTP ${res.status}`);
                                  }
                                  const data = (await res.json()) as CloudflareCostSnapshot;
                                  if (data.range === range) {
                                      adminClientCache.setCloudflare(range, data);
                                  }
                                  return data;
                              })
                              .catch((err: unknown) => {
                                  if (handleFetchError(err)) {
                                      authRedirected = true;
                                  }
                                  return null;
                              }),
                ]);
                if (!isCurrent() || authRedirected) {
                    return;
                }
                if (rwData && rwData.range === range) {
                    storeCoreSnapshot(rwData);
                } else if (failedCore && !core.value) {
                    errorMessage.value = "Failed to load Core billing and metrics.";
                }
                if (cfData && cfData.range === range) {
                    storeWebSnapshot(cfData);
                }
            } catch {
                // Handled cleanly on manual refresh.
            } finally {
                if (isCurrent()) {
                    coreAttempted.value = true;
                    webAttempted.value = true;
                }
            }
        });
    }

    async function refreshAll(): Promise<void> {
        const range = selectedRange.value;
        errorMessage.value = null;
        prefetchController?.abort();
        inFlightPrefetch = null;

        await fetchTask.run(async ({ signal, isCurrent }) => {
            try {
                const [rwRes, cfRes] = await Promise.all([
                    fetch(`/api/admin/railway?range=${range}&refresh=1`, { signal }),
                    fetch(`/api/admin/cloudflare?range=${range}&refresh=1`, { signal }),
                ]);
                for (const res of [rwRes, cfRes]) {
                    if (handleAuthFailure(res)) {
                        return;
                    }
                }
                if (!isCurrent()) {
                    return;
                }
                if (!rwRes.ok) {
                    errorMessage.value = "Failed to refresh Core billing and metrics.";
                } else {
                    const data = (await rwRes.json()) as RailwayCostSnapshot;
                    if (isCurrent() && data.range === range) {
                        adminClientCache.clearRailway();
                        railwayByRange.value = { [range]: data };
                        storeCoreSnapshot(data);
                    }
                }
                if (cfRes.ok) {
                    const data = (await cfRes.json()) as CloudflareCostSnapshot;
                    if (isCurrent() && data.range === range) {
                        adminClientCache.clearCloudflare();
                        cloudflareByRange.value = { [range]: data };
                        storeWebSnapshot(data);
                    }
                }
            } catch {
                if (isCurrent()) {
                    errorMessage.value = "Failed to refresh billing and metrics.";
                }
            }
        });
    }

    onMounted(() => {
        void loadInitial();
    });

    onBeforeUnmount(() => {
        prefetchController?.abort();
        prefetchController = null;
        inFlightPrefetch = null;
    });

    const activeCoreRange = computed<RailwayCostSnapshot | null>(
        () => railwayByRange.value[selectedRange.value] ?? null,
    );
    const activeWebRange = computed<CloudflareCostSnapshot | null>(
        () => cloudflareByRange.value[selectedRange.value] ?? null,
    );

    const core = computed<RailwayCostSnapshot | null>(
        () =>
            activeCoreRange.value ??
            railwayByRange.value["24h"] ??
            Object.values(railwayByRange.value)[0] ??
            railwaySummary.value,
    );

    const web = computed<CloudflareCostSnapshot | null>(
        () =>
            activeWebRange.value ??
            cloudflareByRange.value["24h"] ??
            Object.values(cloudflareByRange.value)[0] ??
            cloudflareSummary.value,
    );

    const corePlanLabel = computed(() => formatRailwayPlan(core.value?.billing?.plan));

    const coreBilledMonthlyUsd = computed<number | null>(() =>
        core.value?.available ? core.value.estimated_monthly_usd : null,
    );

    const webBilledMonthlyUsd = computed<number | null>(() =>
        web.value?.configured && web.value.available ? web.value.estimated_monthly_usd : null,
    );

    const combinedMonthlyUsd = computed<number | null>(() => {
        if (coreBilledMonthlyUsd.value === null && webBilledMonthlyUsd.value === null) {
            return null;
        }
        return (coreBilledMonthlyUsd.value ?? 0) + (webBilledMonthlyUsd.value ?? 0);
    });

    const totalOverageMonthlyUsd = computed(() => {
        const coreOverage = core.value?.available ? core.value.overage_monthly_usd : 0;
        const webOverage =
            web.value?.configured && web.value.available ? web.value.overage_monthly_usd : 0;
        return coreOverage + webOverage;
    });

    const monthlyBillStatusDot = computed<MetricStatusDot | undefined>(() => {
        if (combinedMonthlyUsd.value === null) {
            return undefined;
        }
        return totalOverageMonthlyUsd.value > 0 ? "error" : "online";
    });

    const combinedMonthlyMeta = computed(() => {
        const coreAvail = Boolean(core.value?.available);
        const webAvail = Boolean(web.value?.configured && web.value.available);
        if (coreAvail && webAvail) {
            return "Core + Web";
        }
        if (webAvail) {
            return "Web";
        }
        return corePlanLabel.value;
    });

    const combinedMonthlyDetail = computed(() => {
        const coreUsd = coreBilledMonthlyUsd.value;
        const webUsd = webBilledMonthlyUsd.value;
        const overageSuffix =
            totalOverageMonthlyUsd.value > 0
                ? ` · +${formatUsd(totalOverageMonthlyUsd.value)} overage`
                : "";
        if (coreUsd !== null && webUsd !== null) {
            return `Core ${formatUsd(coreUsd)} · Web ${formatUsd(webUsd)}${overageSuffix}`;
        }
        if (coreUsd !== null) {
            const base = formatRunRateWindow(core.value?.billing?.observed_hours);
            return `Core ${base}${overageSuffix}`;
        }
        if (webUsd !== null) {
            return `Web ${web.value!.plan === "paid" ? "Paid" : "Free"}${overageSuffix}`;
        }
        return "Monthly run-rate";
    });

    const cycleRangeDetail = computed(() => {
        const billing = core.value?.billing;
        return (
            formatCycleRange(billing?.cycle_start, billing?.cycle_end, timeZone.value) ??
            "Current billing cycle"
        );
    });

    const coreUsageCardValue = computed(() => {
        if (!core.value?.available) {
            return "-";
        }
        return `${formatUsd(core.value.metered_monthly_usd)}/mo`;
    });

    const coreUsageCardMeta = computed(() => {
        if (!core.value?.available) {
            return undefined;
        }
        const credit = core.value.billing?.included_credit_usd ?? null;
        if (typeof credit === "number" && credit > 0) {
            return `${formatQuotaPercent(core.value.metered_monthly_usd / credit)} of $${credit} credit`;
        }
        if (core.value.billing?.cycle_end) {
            return `Est. ${formatUsd(core.value.billing.metered_cycle_forecast_usd)}`;
        }
        return undefined;
    });

    const coreUsageStatusDot = computed<MetricStatusDot | undefined>(() => {
        if (!core.value?.available) {
            return undefined;
        }
        const credit = core.value.billing?.included_credit_usd ?? null;
        if (typeof credit !== "number" || credit <= 0) {
            return "online";
        }
        const ratio = core.value.metered_monthly_usd / credit;
        if (ratio >= 1) {
            return "error";
        }
        if (ratio >= 0.85) {
            return "warn";
        }
        return "online";
    });

    const coreUsageCardDetail = computed(() => {
        if (!core.value?.available) {
            return cycleRangeDetail.value;
        }
        const hasCreditPlan = (core.value.billing?.included_credit_usd ?? 0) > 0;
        const cyclePart = `${formatUsd(core.value.metered_cycle_usd)} cycle`;
        if (hasCreditPlan && core.value.overage_monthly_usd > 0) {
            return `${cycleRangeDetail.value} · +${formatUsd(core.value.overage_monthly_usd)} overage`;
        }
        return `${cycleRangeDetail.value} · ${cyclePart}`;
    });

    const burnPaceSummary = computed(() => computeBurnPaceSummary(core.value));
    const quotaPeakSummary = computed(() => computeQuotaPeakSummary(core.value, web.value));

    function seriesByMeasurement(measurement: string) {
        return (
            activeCoreRange.value?.metrics.find((m) => m.measurement === measurement)?.points ?? []
        );
    }

    const mergedCoreMetrics = computed(() =>
        mergeDualMetricSeries(
            seriesByMeasurement("CPU_USAGE"),
            seriesByMeasurement("MEMORY_USAGE_GB"),
        ),
    );

    const coreChartSubtitle = computed(() => `${selectedRange.value} · ${timeZoneLabel.value}`);

    const coreChartLabels = computed(() =>
        mergedCoreMetrics.value.timestamps.map((ts) =>
            formatShortTime(ts, selectedRange.value, timeZone.value),
        ),
    );

    const coreChartTooltipLabels = computed(() =>
        mergedCoreMetrics.value.timestamps.map((ts) =>
            formatDateTime(new Date(ts * 1000).toISOString(), timeZone.value),
        ),
    );

    const coreInsights = computed(() =>
        computeCoreChartInsights(mergedCoreMetrics.value, core.value?.billing?.cycle_days ?? 30),
    );

    const coreCostDrivers = computed(() => computeCoreCostDrivers(core.value?.breakdown ?? []));

    const coreDeployMarkers = computed<ChartVerticalMarker[]>(() => {
        const list =
            core.value?.deployments ??
            (core.value?.latest_deployment ? [core.value.latest_deployment] : []);
        const liveDeploys = list.filter(
            (d) => !NON_LIVE_RAILWAY_DEPLOY_STATUSES.has(d.status.toUpperCase()),
        );
        return projectEventsToChartMarkers(
            mergedCoreMetrics.value.timestamps,
            liveDeploys.map((d) => ({
                id: d.id,
                createdAt: d.created_at,
                label: "Deployed",
                detail: formatDateTime(d.created_at, timeZone.value),
            })),
        );
    });

    const coreChartTitle = computed(() =>
        coreChartMode.value === "cost" ? "Estimated compute pace" : "CPU & Memory",
    );

    const coreChartLeftAxisLabel = computed(() =>
        coreChartMode.value === "cost" ? "$/mo" : "vCPU",
    );

    const coreChartRightAxisLabel = computed(() =>
        coreChartMode.value === "cost" ? undefined : coreInsights.value.memoryUnit,
    );

    const coreChartLeftAxisPrefix = computed(() =>
        coreChartMode.value === "cost" ? "$" : undefined,
    );

    const coreChartSeries = computed<ChartSeries[]>(() => {
        const ins = coreInsights.value;
        if (coreChartMode.value === "cost") {
            return [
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
            ];
        }
        return [
            {
                id: "cpu",
                label: "CPU (vCPU)",
                color: "var(--chart-1)",
                values: mergedCoreMetrics.value.leftValues,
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
    });

    const coreChartKpis = computed<ChartKpiItem[]>(() => {
        const ins = coreInsights.value;
        if (!ins.hasData) {
            return [];
        }
        if (coreChartMode.value === "cost") {
            const items: ChartKpiItem[] = [
                {
                    id: "avg_pace",
                    label: "Avg run-rate",
                    value: ins.avgTotalUsdMo !== null ? `${formatUsd(ins.avgTotalUsdMo)}/mo` : "-",
                },
                {
                    id: "peak_pace",
                    label: "Peak pace",
                    value:
                        ins.peakTotalUsdMo !== null ? `${formatUsd(ins.peakTotalUsdMo)}/mo` : "-",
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
                    dotColor: "var(--chart-1)",
                },
            ];
            return items;
        }
        const items: ChartKpiItem[] = [
            {
                id: "cpu_avg",
                label: "CPU avg / peak",
                value: ins.avgCpu !== null ? formatPointValue(ins.avgCpu) : "-",
                sub: ins.peakCpu !== null ? `/ ${formatPointValue(ins.peakCpu, "vCPU")}` : "vCPU",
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
        ];
        if (ins.avgTotalUsdMo !== null) {
            items.push({
                id: "window_pace",
                label: "Window compute pace",
                value: `~${formatUsd(ins.avgTotalUsdMo)}/mo`,
                sub:
                    ins.memCostSharePct !== null && ins.cpuCostSharePct !== null
                        ? `(${ins.memCostSharePct}% Mem · ${ins.cpuCostSharePct}% CPU)`
                        : undefined,
            });
        }
        if (coreDeployMarkers.value.length > 0) {
            items.push({
                id: "deploys",
                label: "Deploys",
                value: formatNumber(coreDeployMarkers.value.length),
            });
        }
        return items;
    });

    const coreChartReferenceLines = computed<ChartReferenceLine[]>(() => {
        if (coreChartMode.value !== "cost") {
            return [];
        }
        const credit = core.value?.billing?.included_credit_usd ?? null;
        if (typeof credit !== "number" || !Number.isFinite(credit) || credit <= 0) {
            return [];
        }
        return [
            {
                id: "included-credit",
                value: credit,
                label: `${formatUsd(credit)} included credit pace`,
                color: "var(--chart-warn)",
                labelColor: "var(--chart-warn-text)",
            },
        ];
    });

    const coreChartTooltipFootnotes = computed<readonly (readonly ChartTooltipNote[] | null)[]>(
        () => {
            const ins = coreInsights.value;
            const len = mergedCoreMetrics.value.timestamps.length;
            const out: Array<readonly ChartTooltipNote[] | null> = [];
            for (let i = 0; i < len; i++) {
                const cpu = mergedCoreMetrics.value.leftValues[i] ?? null;
                const memGb = mergedCoreMetrics.value.rightValues[i] ?? null;
                const cpuUsd = ins.cpuUsdMoValues[i] ?? null;
                const memUsd = ins.memUsdMoValues[i] ?? null;
                const totalUsd = ins.totalUsdMoValues[i] ?? null;
                if (coreChartMode.value === "cost") {
                    const parts: string[] = [];
                    if (cpu !== null) {
                        parts.push(`CPU ${formatPointValue(cpu, "vCPU")}`);
                    }
                    if (memGb !== null) {
                        parts.push(`Mem ${formatMemoryAmountFromGb(memGb, ins.memoryUnit)}`);
                    }
                    out.push(parts.length > 0 ? [{ value: parts.join(" · ") }] : null);
                } else {
                    if (totalUsd === null) {
                        out.push(null);
                    } else {
                        const split: string[] = [];
                        if (memUsd !== null) {
                            split.push(`Mem ${formatUsd(memUsd)}`);
                        }
                        if (cpuUsd !== null) {
                            split.push(`CPU ${formatUsd(cpuUsd)}`);
                        }
                        const suffix = split.length > 0 ? ` (${split.join(" · ")})` : "";
                        out.push([
                            {
                                value: `Est. pace ~${formatUsd(totalUsd)}/mo${suffix}`,
                            },
                        ]);
                    }
                }
            }
            return out;
        },
    );

    const alignedWebMetrics = computed(() =>
        alignCloudflareMetricSeries(activeWebRange.value?.metrics ?? []),
    );

    const webInsights = computed(() =>
        computeWebChartInsights(alignedWebMetrics.value, selectedRange.value),
    );

    const webChartSubtitle = computed(() =>
        selectedRange.value === "30d"
            ? "30d · UTC"
            : `${selectedRange.value} · ${timeZoneLabel.value}`,
    );
    const webChartTimestamps = computed(() => alignedWebMetrics.value.timestamps);
    const webChartLabels = computed(() =>
        webChartTimestamps.value.map((ts) =>
            formatShortTime(
                ts,
                selectedRange.value,
                selectedRange.value === "30d" ? "UTC" : timeZone.value,
            ),
        ),
    );
    const webChartTooltipLabels = computed(() =>
        webChartTimestamps.value.map((ts) => {
            const iso = new Date(ts * 1000).toISOString();
            if (selectedRange.value === "30d") {
                return `${formatCalendarDayUtc(iso.slice(0, 10))} (UTC)`;
            }
            return formatDateTime(iso, timeZone.value);
        }),
    );

    const webChartSeries = computed<ChartSeries[]>(() => {
        const seriesList: ChartSeries[] = [
            {
                id: "requests",
                label: "Requests",
                color: "var(--chart-1)",
                values: alignedWebMetrics.value.requests,
                yAxis: "left",
                unit: "reqs",
            },
            {
                id: "cpu_p50",
                label: "CPU P50 (ms)",
                color: "var(--chart-secondary)",
                values: alignedWebMetrics.value.cpuP50Ms,
                yAxis: "right",
                unit: "ms",
            },
        ];
        if (webInsights.value.hasP99) {
            seriesList.push({
                id: "cpu_p99",
                label: "CPU P99 (ms)",
                color: "var(--chart-secondary)",
                values: alignedWebMetrics.value.cpuP99Ms,
                yAxis: "right",
                unit: "ms",
                dashed: true,
                fill: false,
            });
        }
        return seriesList;
    });

    const webChartKpis = computed<ChartKpiItem[]>(() => {
        const ins = webInsights.value;
        if (!ins.hasData) {
            return [];
        }
        const items: ChartKpiItem[] = [
            {
                id: "requests",
                label: "Requests",
                value: formatCompactNumber(ins.totalRequests),
                sub: `Peak ${formatNumber(ins.peakRequests)}${ins.slotUnitSuffix}`,
                dotColor: "var(--chart-1)",
            },
            {
                id: "errors",
                label: "Errors",
                value: formatNumber(ins.totalErrors),
                sub: ins.totalRequests > 0 ? `(${formatPercent(ins.errorRate, 2)})` : undefined,
                dotColor: ins.totalErrors > 0 ? "var(--chart-err)" : "var(--chart-hit)",
                tone: ins.totalErrors > 0 ? "error" : "default",
            },
            {
                id: "cpu_p50",
                label: "CPU P50 avg",
                value: ins.avgCpuP50Ms !== null ? `${ins.avgCpuP50Ms.toFixed(1)} ms` : "-",
                dotColor: "var(--chart-secondary)",
            },
            {
                id: "cpu_tail",
                label: ins.hasP99 ? "CPU P99 peak" : "CPU P50 peak",
                value: ins.hasP99
                    ? ins.peakCpuP99Ms !== null
                        ? `${ins.peakCpuP99Ms.toFixed(1)} ms`
                        : "-"
                    : ins.peakCpuP50Ms !== null
                      ? `${ins.peakCpuP50Ms.toFixed(1)} ms`
                      : "-",
            },
        ];
        return items;
    });

    const webErrorHighlights = computed<ChartPointHighlight[]>(() => {
        const out: ChartPointHighlight[] = [];
        const errs = alignedWebMetrics.value.errors;
        const reqs = alignedWebMetrics.value.requests;
        for (let i = 0; i < errs.length; i++) {
            const err = errs[i];
            if (typeof err === "number" && err > 0) {
                const req = reqs[i];
                out.push({
                    id: `web-err-${i}`,
                    x: i,
                    y: typeof req === "number" && Number.isFinite(req) ? req : 0,
                    color: "var(--chart-err)",
                    yAxis: "left",
                });
            }
        }
        return out;
    });

    const webExtraLegendBadge = computed(() => {
        const totalErrors = webInsights.value.totalErrors;
        if (totalErrors <= 0) {
            return null;
        }
        return {
            label: `Errors (${formatNumber(totalErrors)})`,
            dotColor: "var(--chart-err)",
            yAxis: "left" as const,
        };
    });

    const webChartTooltipFootnotes = computed<readonly (readonly ChartTooltipNote[] | null)[]>(
        () => {
            const errs = alignedWebMetrics.value.errors;
            const reqs = alignedWebMetrics.value.requests;
            return errs.map((err, i) => {
                if (typeof err !== "number" || err <= 0) {
                    return null;
                }
                const req = reqs[i] ?? 0;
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
            });
        },
    );

    const webDeployMarkers = computed<ChartVerticalMarker[]>(() => {
        const list = web.value?.deployments ?? [];
        return projectEventsToChartMarkers(
            webChartTimestamps.value,
            list.map((d) => ({
                id: d.id,
                createdAt: d.created_at,
                label: d.triggered_by === "secret" ? "Secret updated" : "Deployed",
                detail: formatDateTime(d.created_at, timeZone.value),
            })),
        );
    });

    const coreDeploymentHealthy = computed(
        () => core.value?.latest_deployment?.status.toUpperCase() === "SUCCESS",
    );

    const coreSectionMeta = computed(() => {
        const parts: string[] = [];
        if (core.value?.available) {
            parts.push(
                `${formatUsd(core.value.estimated_monthly_usd)}/mo billed`,
                `${formatUsd(core.value.metered_monthly_usd)} metered`,
            );
        }
        if (corePlanLabel.value) {
            parts.push(corePlanLabel.value);
        }
        if (core.value?.billing) {
            parts.push(formatRunRateWindow(core.value.billing.observed_hours));
        }
        return parts.join(" · ");
    });

    const webSectionMeta = computed(() => {
        if (!web.value?.configured) {
            return "Edge · D1 · 1m cron";
        }
        if (!web.value.available) {
            return web.value.plan === "paid" ? "Paid" : "Free tier";
        }
        const planInfo =
            web.value.plan === "paid"
                ? `Paid · ${formatUsd(web.value.base_plan_usd)}/mo base`
                : "Free tier";
        return `${formatUsd(web.value.estimated_monthly_usd)}/mo billed · ${planInfo}`;
    });

    const lastUpdated = computed(() => core.value?.fetched_at ?? web.value?.fetched_at);
    const corePending = computed(
        () =>
            core.value === null &&
            !errorMessage.value &&
            (import.meta.server || fetchTask.loading.value || !coreAttempted.value),
    );
    const coreChartPending = computed(
        () =>
            (import.meta.server || fetchTask.loading.value || !coreAttempted.value) &&
            (activeCoreRange.value === null || activeCoreRange.value.metrics.length === 0),
    );
    const webPending = computed(
        () =>
            web.value === null &&
            !errorMessage.value &&
            (import.meta.server || fetchTask.loading.value || !webAttempted.value),
    );
    const webChartPending = computed(
        () =>
            (import.meta.server || fetchTask.loading.value || !webAttempted.value) &&
            (activeWebRange.value === null ||
                (activeWebRange.value.configured && activeWebRange.value.metrics.length === 0)),
    );

    return {
        selectedRange,
        coreChartMode,
        timeZone,
        timeZoneLabel,
        errorMessage,
        loading: fetchTask.loading,
        lastUpdated,
        core,
        web,
        combinedMonthlyUsd,
        monthlyBillStatusDot,
        combinedMonthlyMeta,
        combinedMonthlyDetail,
        coreUsageCardValue,
        coreUsageCardMeta,
        coreUsageStatusDot,
        coreUsageCardDetail,
        burnPaceSummary,
        quotaPeakSummary,
        coreSectionMeta,
        webSectionMeta,
        coreDeploymentHealthy,
        coreCostDrivers,
        coreChartTitle,
        coreChartSubtitle,
        coreChartLabels,
        coreChartTooltipLabels,
        coreChartSeries,
        coreChartLeftAxisLabel,
        coreChartRightAxisLabel,
        coreChartLeftAxisPrefix,
        coreChartKpis,
        coreChartReferenceLines,
        coreChartTooltipFootnotes,
        coreDeployMarkers,
        webChartSubtitle,
        webChartLabels,
        webChartTooltipLabels,
        webChartSeries,
        webChartKpis,
        webErrorHighlights,
        webExtraLegendBadge,
        webChartTooltipFootnotes,
        webDeployMarkers,
        corePending,
        coreChartPending,
        webPending,
        webChartPending,
        handleRangeHover,
        selectRange,
        refreshAll,
    };
}
