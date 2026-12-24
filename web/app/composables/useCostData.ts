import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type {
    ChartSeries,
    ChartVerticalMarker,
    OverviewEnvelope,
    SegmentedOption,
} from "~~/shared/types/dashboard";
import { COST_RANGES } from "~~/shared/types/railway";
import type { CostRange, RailwayCostSnapshot } from "~~/shared/types/railway";
import type { AdminGuildsResponse } from "~~/shared/types/voicett";
import { mergeDualMetricSeries, projectEventsToChartMarkers } from "~~/shared/utils/chart-markers";
import {
    formatCycleRange,
    formatDateTime,
    formatRailwayPlan,
    formatRunRateWindow,
    formatShortTime,
    formatUsd,
} from "~~/shared/utils/format";

import type { CostBillingMode } from "~/composables/useCostBillingMode";
import { adminClientCache } from "~/utils/admin-cache";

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

export const COST_BILLING_MODE_OPTIONS: readonly SegmentedOption<CostBillingMode>[] = [
    { value: "billed", label: "Billed" },
    { value: "usage", label: "Usage only" },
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

function formatWholeOrUsd(usd: number): string {
    return Number.isInteger(usd) ? `$${usd}` : formatUsd(usd);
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
    const { billingMode, setBillingMode } = useCostBillingMode();
    const { timeZone, timeZoneLabel } = useAdminTimeZone();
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
    const cloudflareSummary = shallowRef<CloudflareCostSnapshot | null>(
        adminClientCache.getCloudflareSummary(),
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

    const corePlanLabel = computed(() => formatRailwayPlan(core.value?.billing?.plan));

    const totalBasePlansUsd = computed(() => {
        const coreBase = core.value?.available ? core.value.base_plan_usd : 0;
        const webBase = web.value?.configured && web.value.available ? web.value.base_plan_usd : 0;
        return coreBase + webBase;
    });

    const billingBasisDescription = computed(() => {
        const baseParts: string[] = [];
        if (core.value?.available && core.value.base_plan_usd > 0) {
            baseParts.push(
                `Railway ${corePlanLabel.value ?? "plan"} ($${core.value.base_plan_usd})`,
            );
        }
        if (web.value?.configured && web.value.available && web.value.base_plan_usd > 0) {
            baseParts.push(`Cloudflare Paid ($${web.value.base_plan_usd})`);
        }
        if (billingMode.value === "billed") {
            if (baseParts.length > 0) {
                return `Includes ${baseParts.join(" + ")} base plans and overages`;
            }
            return "Actual monthly bill estimate across Core and Web";
        }
        if (totalBasePlansUsd.value > 0) {
            return `Excludes ${formatUsd(totalBasePlansUsd.value)}/mo account base plans; shows voicett usage only`;
        }
        return "Shows voicett metered resource usage and overages";
    });

    const coreSelectedMonthlyUsd = computed<number | null>(() => {
        if (!core.value?.available) {
            return null;
        }
        return billingMode.value === "billed"
            ? core.value.estimated_monthly_usd
            : core.value.metered_monthly_usd;
    });

    const webSelectedMonthlyUsd = computed<number | null>(() => {
        if (!web.value?.configured || !web.value.available) {
            return null;
        }
        return billingMode.value === "billed"
            ? web.value.estimated_monthly_usd
            : web.value.overage_monthly_usd;
    });

    const combinedMonthlyUsd = computed<number | null>(() => {
        if (coreSelectedMonthlyUsd.value === null && webSelectedMonthlyUsd.value === null) {
            return null;
        }
        return (coreSelectedMonthlyUsd.value ?? 0) + (webSelectedMonthlyUsd.value ?? 0);
    });

    const combinedMonthlyLabel = computed(() =>
        billingMode.value === "billed" ? "Monthly bill" : "Monthly usage",
    );

    const combinedMonthlyMeta = computed(() => {
        if (billingMode.value === "usage") {
            return totalBasePlansUsd.value > 0
                ? `Excl. ${formatWholeOrUsd(totalBasePlansUsd.value)} base`
                : "Usage only";
        }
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
        const coreUsd = coreSelectedMonthlyUsd.value;
        const webUsd = webSelectedMonthlyUsd.value;
        if (coreUsd !== null && webUsd !== null) {
            return billingMode.value === "usage"
                ? `Core ${formatUsd(coreUsd)} · Web ${formatUsd(webUsd)} overage`
                : `Core ${formatUsd(coreUsd)} · Web ${formatUsd(webUsd)}`;
        }
        if (coreUsd !== null) {
            const base = formatRunRateWindow(core.value?.billing?.observed_hours);
            return `Core ${base}`;
        }
        if (webUsd !== null) {
            return `Web ${web.value!.plan === "paid" ? "Paid" : "Free"}`;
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

    const coreUsageCardLabel = computed(() =>
        billingMode.value === "billed" ? "Core usage" : "Core cycle",
    );

    const coreUsageCardValue = computed(() => {
        if (!core.value?.available) {
            return "-";
        }
        return formatUsd(
            billingMode.value === "billed"
                ? core.value.metered_monthly_usd
                : core.value.metered_cycle_usd,
        );
    });

    const coreUsageCardMeta = computed(() => {
        if (!core.value?.available) {
            return undefined;
        }
        const credit = core.value.billing?.included_credit_usd ?? null;
        if (typeof credit === "number" && credit > 0) {
            const numerator =
                billingMode.value === "billed"
                    ? core.value.metered_monthly_usd
                    : core.value.metered_cycle_usd;
            const pct = Math.round((numerator / credit) * 100);
            return `${pct}% of $${credit} credit`;
        }
        if (core.value.billing?.cycle_end) {
            return `Est. ${formatUsd(core.value.billing.metered_cycle_forecast_usd)}`;
        }
        return undefined;
    });

    const coreUsageCardDetail = computed(() => {
        if (!core.value?.available) {
            return cycleRangeDetail.value;
        }
        const hasCreditPlan = (core.value.billing?.included_credit_usd ?? 0) > 0;
        if (billingMode.value === "billed") {
            const cyclePart = `${formatUsd(core.value.metered_cycle_usd)} cycle`;
            if (hasCreditPlan && core.value.overage_monthly_usd > 0) {
                return `${cycleRangeDetail.value} · +${formatUsd(core.value.overage_monthly_usd)} overage`;
            }
            return `${cycleRangeDetail.value} · ${cyclePart}`;
        }
        return `${cycleRangeDetail.value} · Est. ${formatUsd(core.value.metered_monthly_usd)}/mo`;
    });

    const unitCostBasisLabel = computed(() =>
        billingMode.value === "billed" ? "Billed" : "Usage",
    );

    const costPer1kRequests = computed(() => {
        const reqs = total30dStats.value.requests;
        if (combinedMonthlyUsd.value === null || reqs <= 0) {
            return null;
        }
        return (combinedMonthlyUsd.value / reqs) * 1000;
    });

    const costPerVcHour = computed(() => {
        const hrs = total30dStats.value.vcHours;
        if (combinedMonthlyUsd.value === null || hrs <= 0.05) {
            return null;
        }
        return combinedMonthlyUsd.value / hrs;
    });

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
            if (billingMode.value === "billed") {
                parts.push(
                    `${formatUsd(core.value.estimated_monthly_usd)}/mo billed`,
                    `${formatUsd(core.value.metered_monthly_usd)} metered`,
                );
            } else {
                parts.push(`${formatUsd(core.value.metered_monthly_usd)}/mo metered`);
            }
        }
        if (corePlanLabel.value) {
            parts.push(
                billingMode.value === "usage" && (core.value?.base_plan_usd ?? 0) > 0
                    ? `${corePlanLabel.value} ($${core.value!.base_plan_usd} base excl.)`
                    : corePlanLabel.value,
            );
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
        if (billingMode.value === "billed") {
            const planInfo =
                web.value.plan === "paid"
                    ? `Paid · ${formatUsd(web.value.base_plan_usd)}/mo base`
                    : "Free tier";
            return `${formatUsd(web.value.estimated_monthly_usd)}/mo billed · ${planInfo}`;
        }
        return web.value.plan === "paid"
            ? `${formatUsd(web.value.overage_monthly_usd)}/mo overage · Paid ($${web.value.base_plan_usd} base excl.)`
            : `${formatUsd(web.value.overage_monthly_usd)}/mo overage · Free tier`;
    });

    const lastUpdated = computed(() => core.value?.fetched_at ?? web.value?.fetched_at);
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
        billingMode,
        setBillingMode,
        timeZone,
        timeZoneLabel,
        errorMessage,
        loading: fetchTask.loading,
        lastUpdated,
        core,
        web,
        total30dStats,
        billingBasisDescription,
        combinedMonthlyUsd,
        combinedMonthlyLabel,
        combinedMonthlyMeta,
        combinedMonthlyDetail,
        coreUsageCardLabel,
        coreUsageCardValue,
        coreUsageCardMeta,
        coreUsageCardDetail,
        unitCostBasisLabel,
        costPer1kRequests,
        costPerVcHour,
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
