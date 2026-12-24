import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from "vue";
import type { ChartSeries, ChartVerticalMarker } from "~/components/LineChart.vue";
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";
import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import {
    COST_RANGES,
    type CostRange,
    type RailwayCostSnapshot,
} from "~~/shared/types/railway";
import type { AdminGuildsResponse } from "~~/shared/types/voicett";
import {
    mergeDualMetricSeries,
    projectEventsToChartMarkers,
} from "~~/shared/utils/chart-markers";
import {
    formatCycleRangeUtc,
    formatDateTime,
    formatRailwayPlan,
    formatRunRateWindow,
    formatShortTime,
    formatUsd,
} from "~~/shared/utils/format";

const COST_CACHE_TTL_MS = 120_000;
const OVERVIEW_CACHE_TTL_MS = 30_000;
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

export async function useCostData() {
    const selectedRange = ref<CostRange>("24h");
    const errorMessage = ref<string | null>(null);
    const reqFetch = useRequestFetch();
    const { handleAuthFailure } = useAdminAuth();
    const fetchTask = useAbortableTask();

    // SSR-embed the lightweight overview snapshot (includes `usage_30d` scalar totals),
    // keeping external billing APIs off the SSR critical path.
    const initialOverviewAsync = useAsyncData<OverviewEnvelope | null>("admin-cost-overview", () =>
        adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS)
            ? Promise.resolve(adminClientCache.getOverview())
            : adminClientCache.dedup("overview", () =>
                  reqFetch<OverviewEnvelope>("/api/admin/overview").catch(() => null),
              ),
    );

    const overview = shallowRef<OverviewEnvelope | null>(adminClientCache.getOverview());
    const railwayByRange = shallowRef<Partial<Record<CostRange, RailwayCostSnapshot>>>(
        buildInitialRangeMap((r) => adminClientCache.getRailway(r)),
    );
    const cloudflareByRange = shallowRef<Partial<Record<CostRange, CloudflareCostSnapshot>>>(
        buildInitialRangeMap((r) => adminClientCache.getCloudflare(r)),
    );
    const railwaySummary = shallowRef<RailwayCostSnapshot | null>(
        adminClientCache.getRailwaySummary(),
    );
    const guilds30d = shallowRef<AdminGuildsResponse | null>(adminClientCache.getGuilds("30d"));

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
            Boolean(railwayByRange.value[range]?.metrics.length) &&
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
            Boolean(railwayByRange.value[range]?.metrics.length) &&
            adminClientCache.isRailwayFresh(range, COST_CACHE_TTL_MS);
        const webFresh =
            Boolean(cloudflareByRange.value[range]) &&
            adminClientCache.isCloudflareFresh(range, COST_CACHE_TTL_MS);

        if (coreFresh && webFresh) {
            fetchTask.abort();
            return;
        }

        if (inFlightPrefetch && inFlightPrefetch.range === range) {
            // Promote the in-flight hover prefetch into a committed fetch owned by `fetchTask`
            // so hovering another range button can never abort the user's selected range.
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
            Boolean(railwayByRange.value[range]?.metrics.length) &&
            adminClientCache.isRailwayFresh(range, COST_CACHE_TTL_MS);
        const webFresh =
            Boolean(cloudflareByRange.value[range]) &&
            adminClientCache.isCloudflareFresh(range, COST_CACHE_TTL_MS);
        const hasUsage30d = Boolean(overview.value?.overview?.usage_30d);
        const needOverview =
            !overview.value && !adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS);
        const needFallbackGuilds =
            !hasUsage30d &&
            Boolean(overview.value?.overview) &&
            (!guilds30d.value || !adminClientCache.isGuildsFresh("30d", COST_CACHE_TTL_MS));

        if (coreFresh && webFresh && !needOverview && !needFallbackGuilds) {
            return;
        }

        await fetchTask.run(async ({ signal, isCurrent }) => {
            try {
                const [rwRes, cfRes, ovRes, guildsRes] = await Promise.all([
                    coreFresh
                        ? Promise.resolve(null)
                        : fetch(`/api/admin/railway?range=${range}&refresh=0`, { signal }),
                    webFresh
                        ? Promise.resolve(null)
                        : fetch(`/api/admin/cloudflare?range=${range}&refresh=0`, { signal }),
                    needOverview ? fetch("/api/admin/overview", { signal }) : Promise.resolve(null),
                    needFallbackGuilds
                        ? fetch("/api/admin/guilds?range=30d&limit=200", { signal })
                        : Promise.resolve(null),
                ]);
                for (const res of [rwRes, cfRes, ovRes, guildsRes]) {
                    if (res && handleAuthFailure(res)) {
                        return;
                    }
                }
                if (!isCurrent()) {
                    return;
                }
                if (rwRes && rwRes.ok) {
                    const data = (await rwRes.json()) as RailwayCostSnapshot;
                    if (isCurrent() && data.range === range) {
                        storeCoreSnapshot(data);
                    }
                }
                if (cfRes && cfRes.ok) {
                    const data = (await cfRes.json()) as CloudflareCostSnapshot;
                    if (isCurrent() && data.range === range) {
                        storeWebSnapshot(data);
                    }
                }
                if (ovRes && ovRes.ok) {
                    const ovData = (await ovRes.json()) as OverviewEnvelope;
                    if (isCurrent()) {
                        overview.value = ovData;
                        adminClientCache.setOverview(ovData);
                    }
                }
                if (guildsRes && guildsRes.ok) {
                    const gData = (await guildsRes.json()) as AdminGuildsResponse;
                    if (isCurrent()) {
                        guilds30d.value = gData;
                        adminClientCache.setGuilds("30d", gData);
                    }
                }
            } catch {
                // Handled cleanly on manual refresh.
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
                const [rwRes, cfRes, ovRes] = await Promise.all([
                    fetch(`/api/admin/railway?range=${range}&refresh=1`, { signal }),
                    fetch(`/api/admin/cloudflare?range=${range}&refresh=1`, { signal }),
                    fetch("/api/admin/overview?refresh=1", { signal }),
                ]);
                for (const res of [rwRes, cfRes, ovRes]) {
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
                if (ovRes.ok) {
                    const ovData = (await ovRes.json()) as OverviewEnvelope;
                    if (isCurrent()) {
                        overview.value = ovData;
                        adminClientCache.setOverview(ovData);
                    }
                }
            } catch {
                if (isCurrent()) {
                    errorMessage.value = "Failed to refresh billing and metrics.";
                }
            }
        });
    }

    // Register lifecycle hooks synchronously BEFORE awaiting `initialOverviewAsync`.
    onMounted(() => {
        void loadInitial();
    });

    onBeforeUnmount(() => {
        prefetchController?.abort();
        prefetchController = null;
        inFlightPrefetch = null;
    });

    const { data: initialOverview } = await initialOverviewAsync;
    if (initialOverview.value) {
        overview.value = initialOverview.value;
        seedClientCache(
            initialOverview.value,
            () => adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS),
            (v) => adminClientCache.setOverview(v),
        );
    }

    // Active range snapshots strictly drive charts so 24h can NEVER display 7d data.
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
            null,
    );

    const total30dStats = computed(() => {
        const direct = overview.value?.overview?.usage_30d;
        if (direct) {
            return {
                requests: direct.requests,
                vcHours: direct.active_vc_seconds / 3600,
            };
        }
        const list = guilds30d.value?.guilds ?? [];
        let reqs = 0;
        let vcSeconds = 0;
        for (const g of list) {
            reqs += g.requests;
            vcSeconds += g.active_vc_seconds;
        }
        return {
            requests: reqs,
            vcHours: vcSeconds / 3600,
        };
    });

    const combinedMonthlyUsd = computed<number | null>(() => {
        const coreUsd = core.value?.available ? core.value.estimated_monthly_usd : null;
        const webUsd =
            web.value?.configured && web.value.available ? web.value.estimated_monthly_usd : null;
        if (coreUsd === null && webUsd === null) {
            return null;
        }
        return (coreUsd ?? 0) + (webUsd ?? 0);
    });

    const combinedMonthlyDetail = computed(() => {
        const coreAvail = Boolean(core.value?.available);
        const webAvail = Boolean(web.value?.configured && web.value.available);
        if (coreAvail && webAvail) {
            return `Core ${formatUsd(core.value!.estimated_monthly_usd)} · Web ${formatUsd(web.value!.estimated_monthly_usd)}`;
        }
        if (coreAvail) {
            const base = formatRunRateWindow(core.value?.billing?.observed_hours);
            const credit = core.value?.billing?.included_credit_usd;
            if (typeof credit === "number" && credit > 0) {
                return `Core ${base} · $${credit} credit`;
            }
            return `Core ${base}`;
        }
        if (webAvail) {
            return `Web ${web.value!.plan === "paid" ? "Paid" : "Free"}`;
        }
        return "Monthly run-rate";
    });

    const costPer1kRequests = computed(() => {
        const reqs = total30dStats.value.requests;
        if (!core.value?.available || reqs <= 0) {
            return null;
        }
        return (core.value.estimated_monthly_usd / reqs) * 1000;
    });

    const costPerVcHour = computed(() => {
        const hrs = total30dStats.value.vcHours;
        if (!core.value?.available || hrs <= 0.05) {
            return null;
        }
        return core.value.estimated_monthly_usd / hrs;
    });

    function seriesByMeasurement(measurement: string) {
        return (
            activeCoreRange.value?.metrics.find((m) => m.measurement === measurement)?.points ?? []
        );
    }

    // Unified Core CPU + Memory dual-axis time-series & deployment vertical markers
    const mergedCoreMetrics = computed(() =>
        mergeDualMetricSeries(
            seriesByMeasurement("CPU_USAGE"),
            seriesByMeasurement("MEMORY_USAGE_GB"),
        ),
    );

    const coreChartLabels = computed(() =>
        mergedCoreMetrics.value.timestamps.map((ts) => formatShortTime(ts, selectedRange.value)),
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
                detail: formatDateTime(d.created_at),
            })),
        );
    });

    // Web Requests + CPU P50 dual-axis time-series & deployment vertical markers
    const webChartTimestamps = computed(() =>
        (activeWebRange.value?.metrics ?? []).map((p) => p.ts),
    );
    const webChartLabels = computed(() =>
        webChartTimestamps.value.map((ts) => formatShortTime(ts, selectedRange.value)),
    );
    const webChartSeries = computed<ChartSeries[]>(() => [
        {
            id: "requests",
            label: "Requests",
            color: "var(--chart-1)",
            values: (activeWebRange.value?.metrics ?? []).map((p) => p.requests),
            yAxis: "left",
            unit: "reqs",
        },
        {
            id: "cpu_p50",
            label: "CPU P50 (ms)",
            color: "var(--chart-secondary)",
            values: (activeWebRange.value?.metrics ?? []).map((p) => p.cpu_p50_ms),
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
                detail: formatDateTime(d.created_at),
            })),
        );
    });

    const coreDeploymentHealthy = computed(
        () => core.value?.latest_deployment?.status.toUpperCase() === "SUCCESS",
    );
    const corePlanLabel = computed(() => formatRailwayPlan(core.value?.billing?.plan));

    const coreSectionMeta = computed(() => {
        const parts: string[] = [];
        if (corePlanLabel.value) {
            parts.push(corePlanLabel.value);
        }
        if (core.value?.billing) {
            parts.push(formatRunRateWindow(core.value.billing.observed_hours));
            if (
                typeof core.value.billing.included_credit_usd === "number" &&
                core.value.billing.included_credit_usd > 0
            ) {
                parts.push(`$${core.value.billing.included_credit_usd} credit`);
            }
        }
        return parts.join(" · ");
    });

    const webSectionMeta = computed(() => {
        if (!web.value?.configured) {
            return "Edge · D1 · 1m cron";
        }
        if (web.value.plan === "paid") {
            return `Paid · ${formatUsd(web.value.base_plan_usd)}/mo base`;
        }
        return "Free tier";
    });

    const cycleRangeDetail = computed(() => {
        const billing = core.value?.billing;
        return (
            formatCycleRangeUtc(billing?.cycle_start, billing?.cycle_end) ?? "Current billing cycle"
        );
    });

    const cycleForecastMeta = computed(() => {
        const billing = core.value?.billing;
        if (!core.value?.available || !billing?.cycle_end) {
            return undefined;
        }
        return `Est. ${formatUsd(billing.cycle_forecast_usd)}`;
    });

    const corePending = computed(() => fetchTask.loading.value && core.value === null);
    const coreChartPending = computed(
        () =>
            fetchTask.loading.value &&
            (activeCoreRange.value === null || activeCoreRange.value.metrics.length === 0),
    );
    const webPending = computed(() => fetchTask.loading.value && web.value === null);
    const webChartPending = computed(
        () =>
            fetchTask.loading.value &&
            (activeWebRange.value === null ||
                (activeWebRange.value.configured && activeWebRange.value.metrics.length === 0)),
    );

    return {
        selectedRange,
        errorMessage,
        loading: fetchTask.loading,
        core,
        web,
        total30dStats,
        combinedMonthlyUsd,
        combinedMonthlyDetail,
        costPer1kRequests,
        costPerVcHour,
        corePlanLabel,
        coreSectionMeta,
        webSectionMeta,
        cycleRangeDetail,
        cycleForecastMeta,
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
