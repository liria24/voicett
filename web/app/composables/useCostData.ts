import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type { ChartSeries, ChartVerticalMarker, SegmentedOption } from "~~/shared/types/dashboard";
import { COST_RANGES } from "~~/shared/types/railway";
import type { CostRange, RailwayCostSnapshot } from "~~/shared/types/railway";
import { mergeDualMetricSeries, projectEventsToChartMarkers } from "~~/shared/utils/chart-markers";
import {
    computeBurnPaceSummary,
    computeQuotaPeakSummary,
    formatQuotaPercent,
} from "~~/shared/utils/cost-summary";
import type { MetricStatusDot } from "~~/shared/utils/cost-summary";
import {
    formatCycleRange,
    formatDateTime,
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

export const COST_RANGE_OPTIONS: readonly SegmentedOption<CostRange>[] = [
    { value: "1h", label: "1h" },
    { value: "6h", label: "6h" },
    { value: "24h", label: "24h" },
    { value: "3d", label: "3d" },
    { value: "7d", label: "7d" },
    { value: "30d", label: "30d" },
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

    const coreChartLabels = computed(() =>
        mergedCoreMetrics.value.timestamps.map((ts) =>
            formatShortTime(ts, selectedRange.value, timeZone.value),
        ),
    );

    const coreChartSeries = computed<ChartSeries[]>(() => [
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
            label: "Memory (GB)",
            color: "var(--chart-secondary)",
            values: mergedCoreMetrics.value.rightValues,
            yAxis: "right",
            unit: "GB",
        },
    ]);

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

    const mergedWebMetrics = computed(() => {
        const pts = activeWebRange.value?.metrics ?? [];
        return mergeDualMetricSeries(
            pts.map((p) => ({ ts: p.ts, value: p.requests })),
            pts.map((p) => ({ ts: p.ts, value: p.cpu_p50_ms })),
        );
    });

    const webChartTimestamps = computed(() => mergedWebMetrics.value.timestamps);
    const webChartLabels = computed(() =>
        webChartTimestamps.value.map((ts) =>
            formatShortTime(ts, selectedRange.value, timeZone.value),
        ),
    );
    const webChartSeries = computed<ChartSeries[]>(() => [
        {
            id: "requests",
            label: "Requests",
            color: "var(--chart-1)",
            values: mergedWebMetrics.value.leftValues,
            yAxis: "left",
            unit: "reqs",
        },
        {
            id: "cpu_p50",
            label: "CPU P50 (ms)",
            color: "var(--chart-secondary)",
            values: mergedWebMetrics.value.rightValues,
            yAxis: "right",
            unit: "ms",
        },
    ]);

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
        coreChartLabels,
        coreChartSeries,
        coreDeployMarkers,
        webChartLabels,
        webChartSeries,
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
