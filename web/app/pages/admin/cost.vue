<script setup lang="ts">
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
    formatBytes,
    formatCompactNumber,
    formatCycleRangeUtc,
    formatDateTime,
    formatDeploymentStatus,
    formatNumber,
    formatPercent,
    formatRailwayPlan,
    formatRunRateWindow,
    formatShortTime,
    formatUsd,
} from "~~/shared/utils/format";

definePageMeta({
    layout: "admin",
    auth: "user",
});

useHead({
    title: "Cost - voicett",
});

const COST_CACHE_TTL_MS = 120_000;
const OVERVIEW_CACHE_TTL_MS = 30_000;
const NON_LIVE_RAILWAY_DEPLOY_STATUSES = new Set([
    "FAILED",
    "CRASHED",
    "SKIPPED",
    "QUEUED",
    "WAITING",
]);

const selectedRange = ref<CostRange>("24h");
const errorMessage = ref<string | null>(null);

const rangeOptions: readonly SegmentedOption<CostRange>[] = [
    { value: "1h", label: "1h" },
    { value: "6h", label: "6h" },
    { value: "24h", label: "24h" },
    { value: "3d", label: "3d" },
    { value: "7d", label: "7d" },
    { value: "30d", label: "30d" },
];

const rangeSelectItems = rangeOptions.map((opt) => ({
    value: opt.value,
    label: opt.label,
}));

const reqFetch = useRequestFetch();

// SSR-embed the lightweight overview snapshot (includes `usage_30d` scalar totals),
// keeping external billing APIs off the SSR critical path.
const { data: initialOverview } = await useAsyncData<OverviewEnvelope | null>(
    "admin-cost-overview",
    () =>
        adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS)
            ? Promise.resolve(adminClientCache.getOverview())
            : adminClientCache.dedup("overview", () =>
                  reqFetch<OverviewEnvelope>("/api/admin/overview").catch(() => null),
              ),
);

const overview = shallowRef<OverviewEnvelope | null>(
    initialOverview.value ?? adminClientCache.getOverview(),
);
if (
    import.meta.client &&
    initialOverview.value &&
    !adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS)
) {
    adminClientCache.setOverview(initialOverview.value);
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

const railwayByRange = shallowRef<Partial<Record<CostRange, RailwayCostSnapshot>>>(
    buildInitialRangeMap((r) => adminClientCache.getRailway(r)),
);

const cloudflareByRange = shallowRef<Partial<Record<CostRange, CloudflareCostSnapshot>>>(
    buildInitialRangeMap((r) => adminClientCache.getCloudflare(r)),
);

const railwaySummary = shallowRef<RailwayCostSnapshot | null>(adminClientCache.getRailwaySummary());
const guilds30d = shallowRef<AdminGuildsResponse | null>(adminClientCache.getGuilds("30d"));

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

const fetchTask = useAbortableTask();
let prefetchController: AbortController | null = null;
let inFlightPrefetch: InFlightPrefetch | null = null;

function handleAuthFailure(res: Response): boolean {
    if (res.status === 401 || res.status === 403) {
        window.location.href = "/login";
        return true;
    }
    return false;
}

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
            let core: RailwayCostSnapshot | null = railwayByRange.value[range] ?? null;
            let web: CloudflareCostSnapshot | null = cloudflareByRange.value[range] ?? null;

            if (rwRes && !handleAuthFailure(rwRes) && rwRes.ok && !controller.signal.aborted) {
                const data = (await rwRes.json()) as RailwayCostSnapshot;
                if (!controller.signal.aborted && data.range === range) {
                    storeCoreSnapshot(data);
                    core = data;
                }
            }
            if (cfRes && !handleAuthFailure(cfRes) && cfRes.ok && !controller.signal.aborted) {
                const data = (await cfRes.json()) as CloudflareCostSnapshot;
                if (!controller.signal.aborted && data.range === range) {
                    storeWebSnapshot(data);
                    web = data;
                }
            }
            return { core, web, aborted: controller.signal.aborted };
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
    const needOverview = !overview.value && !adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS);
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

onMounted(() => {
    void loadInitial();
});

onBeforeUnmount(() => {
    prefetchController?.abort();
    prefetchController = null;
    inFlightPrefetch = null;
});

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
    const webUsd = web.value?.configured && web.value.available ? web.value.estimated_monthly_usd : null;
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
    const list = core.value?.deployments ?? (core.value?.latest_deployment ? [core.value.latest_deployment] : []);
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
const webChartTimestamps = computed(() => (activeWebRange.value?.metrics ?? []).map((p) => p.ts));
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

function formatUsageValue(value: number): string {
    if (value < 100 && !Number.isInteger(value)) {
        return value.toFixed(2);
    }
    return formatNumber(value);
}

function formatTriggerLabel(raw: string | undefined): string {
    if (!raw) {
        return "Deployment";
    }
    switch (raw.toLowerCase()) {
        case "deployment":
            return "Deploy";
        case "secret":
            return "Secret update";
        case "rollback":
            return "Rollback";
        default:
            return raw.charAt(0).toUpperCase() + raw.slice(1);
    }
}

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
    return formatCycleRangeUtc(billing?.cycle_start, billing?.cycle_end) ?? "Current billing cycle";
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
</script>

<template>
    <AdminPanel
        id="cost"
        title="Cost"
        :loading="fetchTask.loading.value"
        @refresh="refreshAll"
    >
        <template #controls>
            <div class="hidden sm:block">
                <SegmentedControl
                    :model-value="selectedRange"
                    :options="rangeOptions"
                    label="Time range"
                    @update:model-value="selectRange($event)"
                    @hover="handleRangeHover($event)"
                />
            </div>
            <div class="sm:hidden">
                <USelect
                    :model-value="selectedRange"
                    :items="rangeSelectItems"
                    value-key="value"
                    label-key="label"
                    icon="i-ph-clock"
                    color="neutral"
                    variant="outline"
                    size="sm"
                    aria-label="Time range"
                    class="w-[104px] bg-white tabular-nums dark:bg-neutral-950"
                    @update:model-value="selectRange($event as CostRange)"
                />
            </div>
        </template>

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            :description="errorMessage"
            class="mb-6"
        />

        <UAlert
            v-else-if="core && !core.configured"
            color="neutral"
            variant="outline"
            title="Core billing not configured."
            description="Set RAILWAY_API_TOKEN and RAILWAY_PROJECT_ID to load Core billing and resource metrics."
            class="mb-6 bg-white dark:bg-neutral-950"
        />

        <UAlert
            v-else-if="core?.error"
            color="warning"
            variant="subtle"
            title="Partial Core cost data."
            :description="core.error"
            class="mb-6"
        />

        <StatGrid :cols="4">
            <StatCard
                label="Est. monthly"
                :value="combinedMonthlyUsd !== null ? formatUsd(combinedMonthlyUsd) : '-'"
                :meta="web?.configured && web.available ? 'Core + Web' : corePlanLabel"
                :detail="combinedMonthlyDetail"
            />
            <StatCard
                label="Core cycle"
                :value="core?.available ? formatUsd(core.current_cycle_usd) : '-'"
                :meta="cycleForecastMeta"
                :detail="cycleRangeDetail"
            />
            <StatCard
                label="Per 1k requests"
                :value="costPer1kRequests !== null ? formatUsd(costPer1kRequests) : '-'"
                :detail="`${formatNumber(total30dStats.requests)} reqs (30d)`"
            />
            <StatCard
                label="Per VC hour"
                :value="costPerVcHour !== null ? formatUsd(costPerVcHour) : '-'"
                :detail="`${total30dStats.vcHours.toFixed(1)} hrs (30d)`"
            />
        </StatGrid>

        <!-- Core section (Discord bot & TTS runtime infrastructure) -->
        <div class="mt-8">
            <div class="mb-3 flex flex-wrap items-baseline justify-between gap-2">
                <h2
                    class="text-[16px] font-semibold tracking-[-0.02em] text-neutral-950 dark:text-white"
                >
                    Core
                </h2>
                <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                    {{
                        core?.available
                            ? `${formatUsd(core.estimated_monthly_usd)}/mo${coreSectionMeta ? ` · ${coreSectionMeta}` : ""}`
                            : coreSectionMeta || "\u00A0"
                    }}
                </span>
            </div>

            <div class="grid grid-cols-1 gap-6 lg:grid-cols-3">
                <section
                    class="rounded-xl border border-neutral-200 bg-white p-5 lg:col-span-2 dark:border-neutral-800 dark:bg-neutral-950"
                >
                    <h3 class="mb-4 text-[14px] font-semibold text-neutral-950 dark:text-white">
                        Resource breakdown
                    </h3>

                    <USkeleton
                        v-if="corePending"
                        class="h-40 w-full rounded-lg"
                        aria-hidden="true"
                    />

                    <UEmpty
                        v-else-if="!core || core.breakdown.length === 0"
                        variant="naked"
                        description="No billing data."
                        :ui="{
                            root: 'py-8',
                            description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                        }"
                    />

                    <div v-else class="overflow-x-auto">
                        <table class="w-full text-left text-[14px]">
                            <thead>
                                <tr
                                    class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                                >
                                    <th class="whitespace-nowrap pb-2.5 pr-4 font-medium">
                                        Resource
                                    </th>
                                    <th class="whitespace-nowrap pb-2.5 pr-4 text-right font-medium">
                                        Usage (cycle)
                                    </th>
                                    <th class="whitespace-nowrap pb-2.5 text-right font-medium">
                                        Est. monthly
                                    </th>
                                </tr>
                            </thead>
                            <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                                <tr v-for="row in core.breakdown" :key="row.measurement">
                                    <td
                                        class="py-3 pr-4 font-medium text-neutral-950 dark:text-white"
                                    >
                                        {{ row.label }}
                                    </td>
                                    <td
                                        class="whitespace-nowrap py-3 pr-4 text-right text-[13px] tabular-nums text-neutral-600 dark:text-neutral-300"
                                    >
                                        {{ formatUsageValue(row.current_value) }} {{ row.unit }}
                                    </td>
                                    <td
                                        class="whitespace-nowrap py-3 text-right font-medium tabular-nums text-neutral-950 dark:text-white"
                                    >
                                        {{ formatUsd(row.estimated_usd) }}
                                    </td>
                                </tr>
                            </tbody>
                        </table>
                    </div>
                </section>

                <section
                    class="flex flex-col justify-between rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
                >
                    <div>
                        <div class="mb-3 flex items-baseline justify-between gap-2">
                            <h3 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                                Volume (/data)
                            </h3>
                            <span
                                v-if="core?.volume"
                                class="text-[13px] font-medium tabular-nums"
                                :class="
                                    core.volume.usage_ratio > 0.85
                                        ? 'text-amber-600 dark:text-amber-400'
                                        : 'text-neutral-500 dark:text-neutral-400'
                                "
                            >
                                {{ formatPercent(core.volume.usage_ratio) }}
                            </span>
                        </div>

                        <USkeleton
                            v-if="corePending"
                            class="h-12 w-full rounded-lg"
                            aria-hidden="true"
                        />
                        <template v-else-if="core?.volume">
                            <p
                                class="text-[22px] font-semibold leading-none tracking-[-0.025em] tabular-nums text-neutral-950 dark:text-white"
                            >
                                {{ formatNumber(core.volume.current_size_mb) }}
                                <span
                                    class="text-[14px] font-normal text-neutral-500 dark:text-neutral-400"
                                >
                                    / {{ formatNumber(core.volume.size_mb) }} MB
                                </span>
                            </p>
                            <UProgress
                                :model-value="
                                    Math.min(100, Math.round(core.volume.usage_ratio * 1000) / 10)
                                "
                                :max="100"
                                :color="core.volume.usage_ratio > 0.85 ? 'warning' : 'neutral'"
                                size="sm"
                                class="mt-3"
                                :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                            />
                        </template>
                        <p v-else class="text-[13px] text-neutral-500 dark:text-neutral-400">
                            Not configured
                        </p>
                    </div>

                    <div class="mt-6">
                        <USeparator class="mb-5" />
                        <h3 class="mb-3 text-[14px] font-semibold text-neutral-950 dark:text-white">
                            Deployment
                        </h3>

                        <USkeleton
                            v-if="corePending"
                            class="h-20 w-full rounded-lg"
                            aria-hidden="true"
                        />
                        <dl v-else-if="core?.latest_deployment" class="space-y-2 text-[13px]">
                            <div class="flex items-center justify-between gap-2">
                                <dt class="text-neutral-500 dark:text-neutral-400">Status</dt>
                                <dd
                                    class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white"
                                >
                                    <span
                                        class="h-1.5 w-1.5 rounded-full"
                                        :class="
                                            coreDeploymentHealthy
                                                ? 'bg-emerald-500'
                                                : 'bg-amber-500'
                                        "
                                    />
                                    <span>
                                        {{ formatDeploymentStatus(core.latest_deployment.status) }}
                                    </span>
                                </dd>
                            </div>
                            <div class="flex items-center justify-between gap-2">
                                <dt class="text-neutral-500 dark:text-neutral-400">Deployed</dt>
                                <dd class="tabular-nums text-neutral-950 dark:text-white">
                                    {{ formatDateTime(core.latest_deployment.created_at) }}
                                </dd>
                            </div>
                            <div class="flex items-center justify-between gap-2">
                                <dt class="text-neutral-500 dark:text-neutral-400">Region</dt>
                                <dd class="truncate text-neutral-950 dark:text-white">
                                    {{ core.latest_deployment.region ?? "asia-southeast1-eqsg3a" }}
                                </dd>
                            </div>
                        </dl>
                        <p v-else class="text-[13px] text-neutral-500 dark:text-neutral-400">
                            Deployment status unavailable
                        </p>
                    </div>
                </section>
            </div>

            <div class="mt-6">
                <LineChart
                    title="CPU & Memory"
                    subtitle="UTC"
                    :labels="coreChartLabels"
                    :series="coreChartSeries"
                    unit="vCPU"
                    right-unit="GB"
                    :markers="coreDeployMarkers"
                    marker-legend-label="Deploy"
                    :aspect-width="1040"
                    :height="240"
                    :loading="coreChartPending"
                />
            </div>
        </div>

        <!-- Web section (Admin console, public status page, D1, cron) -->
        <div class="mt-10 border-t border-neutral-200 pt-8 dark:border-neutral-800">
            <div class="mb-3 flex flex-wrap items-baseline justify-between gap-2">
                <h2
                    class="text-[16px] font-semibold tracking-[-0.02em] text-neutral-950 dark:text-white"
                >
                    Web
                </h2>
                <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                    {{
                        web?.configured && web.available
                            ? `${formatUsd(web.estimated_monthly_usd)}/mo · ${webSectionMeta}`
                            : webSectionMeta
                    }}
                </span>
            </div>

            <UAlert
                v-if="web?.configured && web.error"
                color="warning"
                variant="subtle"
                title="Partial Web metrics data."
                :description="web.error"
                class="mb-6"
            />

            <div v-if="webPending" class="grid grid-cols-1 gap-6 lg:grid-cols-3" aria-hidden="true">
                <USkeleton class="h-56 rounded-xl lg:col-span-2" />
                <USkeleton class="h-56 rounded-xl" />
            </div>

            <template v-else-if="web && !web.configured">
                <section
                    class="rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
                >
                    <div class="grid grid-cols-1 gap-6 md:grid-cols-2">
                        <div>
                            <h3
                                class="mb-3 text-[14px] font-semibold text-neutral-950 dark:text-white"
                            >
                                Runtime profile
                            </h3>
                            <dl class="space-y-2 text-[13px]">
                                <div class="flex items-center justify-between gap-2">
                                    <dt class="text-neutral-500 dark:text-neutral-400">Hosting</dt>
                                    <dd class="font-medium text-neutral-950 dark:text-white">
                                        Edge worker ({{ web.script_name }})
                                    </dd>
                                </div>
                                <div class="flex items-center justify-between gap-2">
                                    <dt class="text-neutral-500 dark:text-neutral-400">Database</dt>
                                    <dd class="text-neutral-950 dark:text-white">D1 SQLite</dd>
                                </div>
                                <div class="flex items-center justify-between gap-2">
                                    <dt class="text-neutral-500 dark:text-neutral-400">Schedule</dt>
                                    <dd class="tabular-nums text-neutral-950 dark:text-white">
                                        Every 1m (uptime & cache)
                                    </dd>
                                </div>
                            </dl>
                        </div>

                        <div
                            class="flex flex-col justify-center border-t border-neutral-100 pt-4 md:border-l md:border-t-0 md:pl-6 md:pt-0 dark:border-neutral-900"
                        >
                            <p class="text-[14px] font-medium text-neutral-950 dark:text-white">
                                Usage metrics not connected
                            </p>
                            <p class="mt-1 text-[13px] text-neutral-500 dark:text-neutral-400">
                                Configure CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID to display
                                Web request volume, CPU latency, D1 usage, estimated cost, and
                                deployment history.
                            </p>
                        </div>
                    </div>
                </section>
            </template>

            <template v-else-if="web">
                <div class="grid grid-cols-1 gap-6 lg:grid-cols-3">
                    <section
                        class="rounded-xl border border-neutral-200 bg-white p-5 lg:col-span-2 dark:border-neutral-800 dark:bg-neutral-950"
                    >
                        <h3 class="mb-4 text-[14px] font-semibold text-neutral-950 dark:text-white">
                            Usage & quota
                        </h3>

                        <UEmpty
                            v-if="web.breakdown.length === 0"
                            variant="naked"
                            description="No usage data for this billing month."
                            :ui="{
                                root: 'py-8',
                                description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                            }"
                        />

                        <div v-else class="overflow-x-auto">
                            <table class="w-full text-left text-[14px]">
                                <thead>
                                    <tr
                                        class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                                    >
                                        <th class="whitespace-nowrap pb-2.5 pr-4 font-medium">
                                            Resource
                                        </th>
                                        <th
                                            class="whitespace-nowrap pb-2.5 pr-4 text-right font-medium"
                                        >
                                            Usage (month)
                                        </th>
                                        <th
                                            class="hidden whitespace-nowrap pb-2.5 pr-4 text-right font-medium sm:table-cell"
                                        >
                                            Included
                                        </th>
                                        <th class="whitespace-nowrap pb-2.5 text-right font-medium">
                                            Est. monthly
                                        </th>
                                    </tr>
                                </thead>
                                <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                                    <tr v-for="row in web.breakdown" :key="row.key">
                                        <td
                                            class="py-3 pr-4 font-medium text-neutral-950 dark:text-white"
                                        >
                                            {{ row.label }}
                                        </td>
                                        <td
                                            class="whitespace-nowrap py-3 pr-4 text-right text-[13px] tabular-nums text-neutral-600 dark:text-neutral-300"
                                        >
                                            {{ row.display_usage }}
                                        </td>
                                        <td
                                            class="hidden whitespace-nowrap py-3 pr-4 text-right text-[13px] tabular-nums text-neutral-500 sm:table-cell dark:text-neutral-400"
                                        >
                                            {{ row.included_quota }}
                                        </td>
                                        <td
                                            class="whitespace-nowrap py-3 text-right font-medium tabular-nums text-neutral-950 dark:text-white"
                                        >
                                            {{ formatUsd(row.estimated_usd) }}
                                        </td>
                                    </tr>
                                </tbody>
                            </table>
                        </div>
                    </section>

                    <section
                        class="flex flex-col justify-between rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
                    >
                        <div>
                            <div class="mb-3 flex items-baseline justify-between gap-2">
                                <h3
                                    class="text-[14px] font-semibold text-neutral-950 dark:text-white"
                                >
                                    Database (D1)
                                </h3>
                                <span
                                    v-if="web.d1"
                                    class="text-[13px] font-medium tabular-nums text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ formatPercent(web.d1.usage_ratio, 2) }}
                                </span>
                            </div>

                            <template v-if="web.d1">
                                <p
                                    class="text-[22px] font-semibold leading-none tracking-[-0.025em] tabular-nums text-neutral-950 dark:text-white"
                                >
                                    {{ formatBytes(web.d1.database_size_bytes) }}
                                    <span
                                        class="text-[14px] font-normal text-neutral-500 dark:text-neutral-400"
                                    >
                                        / 5 GB
                                    </span>
                                </p>
                                <UProgress
                                    :model-value="
                                        Math.min(100, Math.round(web.d1.usage_ratio * 1000) / 10)
                                    "
                                    :max="100"
                                    color="neutral"
                                    size="sm"
                                    class="mt-3"
                                    :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                                />
                                <p
                                    class="mt-2.5 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ formatCompactNumber(web.d1.read_queries) }} reads ·
                                    {{ formatCompactNumber(web.d1.write_queries) }} writes
                                </p>
                            </template>
                            <p v-else class="text-[13px] text-neutral-500 dark:text-neutral-400">
                                Storage metrics unavailable
                            </p>
                        </div>

                        <div class="mt-6">
                            <USeparator class="mb-5" />
                            <h3
                                class="mb-3 text-[14px] font-semibold text-neutral-950 dark:text-white"
                            >
                                Deployment
                            </h3>

                            <dl v-if="web.latest_deployment" class="space-y-2 text-[13px]">
                                <div class="flex items-center justify-between gap-2">
                                    <dt class="text-neutral-500 dark:text-neutral-400">Deployed</dt>
                                    <dd class="tabular-nums text-neutral-950 dark:text-white">
                                        {{ formatDateTime(web.latest_deployment.created_at) }}
                                    </dd>
                                </div>
                                <div class="flex items-center justify-between gap-2">
                                    <dt class="text-neutral-500 dark:text-neutral-400">Trigger</dt>
                                    <dd class="text-neutral-950 dark:text-white">
                                        {{ formatTriggerLabel(web.latest_deployment.triggered_by) }}
                                    </dd>
                                </div>
                                <div class="flex items-center justify-between gap-2">
                                    <dt class="text-neutral-500 dark:text-neutral-400">Schedule</dt>
                                    <dd class="tabular-nums text-neutral-950 dark:text-white">
                                        1m uptime cron
                                    </dd>
                                </div>
                            </dl>
                            <p v-else class="text-[13px] text-neutral-500 dark:text-neutral-400">
                                Deployment history unavailable
                            </p>
                        </div>
                    </section>
                </div>

                <div class="mt-6">
                    <LineChart
                        title="Requests & CPU"
                        subtitle="UTC"
                        :labels="webChartLabels"
                        :series="webChartSeries"
                        unit="reqs"
                        right-unit="ms"
                        :markers="webDeployMarkers"
                        marker-legend-label="Deploy"
                        :aspect-width="1040"
                        :height="240"
                        :loading="webChartPending"
                    />
                </div>
            </template>
        </div>
    </AdminPanel>
</template>
