<script setup lang="ts">
import type { ChartSeries } from "~/components/LineChart.vue";
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type { RailwayCostSnapshot } from "~~/shared/types/railway";
import type { AdminGuildsResponse } from "~~/shared/types/voicett";
import {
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

type CostRange = "24h" | "7d";

const COST_CACHE_TTL_MS = 120_000;
const OVERVIEW_CACHE_TTL_MS = 30_000;

const selectedRange = ref<CostRange>("24h");
const errorMessage = ref<string | null>(null);

const rangeOptions: readonly SegmentedOption<CostRange>[] = [
    { value: "24h", label: "24h" },
    { value: "7d", label: "7d" },
];

const reqFetch = useRequestFetch();

// SSR-embed the lightweight overview snapshot (includes `usage_30d` scalar totals), avoiding
// the old 200-guild payload fetch while keeping slow Railway GraphQL off the SSR critical path.
const { data: initialOverview } = await useAsyncData<OverviewEnvelope | null>(
    "admin-cost-overview",
    () =>
        adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS)
            ? Promise.resolve(adminClientCache.getOverview())
            : adminClientCache.dedup("overview", () =>
                  reqFetch<OverviewEnvelope>("/api/admin/overview").catch(() => null),
              ),
);

const overview = ref<OverviewEnvelope | null>(
    initialOverview.value ?? adminClientCache.getOverview(),
);
if (import.meta.client && initialOverview.value && !adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS)) {
    adminClientCache.setOverview(initialOverview.value);
}

const snapshotsByRange = ref<Partial<Record<CostRange, RailwayCostSnapshot>>>({
    "24h": adminClientCache.getRailway("24h") ?? undefined,
    "7d": adminClientCache.getRailway("7d") ?? undefined,
});

const railwaySummary = ref<RailwayCostSnapshot | null>(adminClientCache.getRailwaySummary());
// Fallback only when talking to an older Go backend without `overview.usage_30d`.
const guilds30d = ref<AdminGuildsResponse | null>(adminClientCache.getGuilds("30d"));

const fetchTask = useAbortableTask();
let prefetchController: AbortController | null = null;
let inFlightPrefetch: { range: CostRange; promise: Promise<RailwayCostSnapshot | null> } | null =
    null;

function handleAuthFailure(res: Response): boolean {
    if (res.status === 401 || res.status === 403) {
        window.location.href = "/login";
        return true;
    }
    return false;
}

function storeSnapshot(snap: RailwayCostSnapshot): void {
    adminClientCache.setRailway(snap.range, snap);
    railwaySummary.value = snap;
    snapshotsByRange.value = {
        ...snapshotsByRange.value,
        [snap.range]: snap,
    };
}

function handleRangeHover(range: CostRange): void {
    if (range !== selectedRange.value) {
        void prefetchRange(range);
    }
}

function prefetchRange(range: CostRange): Promise<RailwayCostSnapshot | null> {
    if (
        snapshotsByRange.value[range]?.metrics.length &&
        adminClientCache.isRailwayFresh(range, COST_CACHE_TTL_MS)
    ) {
        return Promise.resolve(snapshotsByRange.value[range] ?? null);
    }
    if (inFlightPrefetch && inFlightPrefetch.range === range) {
        return inFlightPrefetch.promise;
    }

    prefetchController?.abort();
    const controller = new AbortController();
    prefetchController = controller;

    const workPromise = (async (): Promise<RailwayCostSnapshot | null> => {
        try {
            const res = await fetch(`/api/admin/railway?range=${range}&refresh=0`, {
                signal: controller.signal,
            });
            if (handleAuthFailure(res) || !res.ok || controller.signal.aborted) {
                return null;
            }
            const data = (await res.json()) as RailwayCostSnapshot;
            if (!controller.signal.aborted && data.range === range) {
                storeSnapshot(data);
                return data;
            }
            return null;
        } catch {
            return null;
        }
    })();

    inFlightPrefetch = { range, promise: workPromise };
    void workPromise.finally(() => {
        if (inFlightPrefetch?.promise === workPromise) {
            inFlightPrefetch = null;
        }
    });
    return workPromise;
}

async function selectRange(range: CostRange): Promise<void> {
    selectedRange.value = range;
    errorMessage.value = null;

    const existing = snapshotsByRange.value[range];
    if (
        existing &&
        existing.metrics.length > 0 &&
        adminClientCache.isRailwayFresh(range, COST_CACHE_TTL_MS)
    ) {
        fetchTask.abort();
        return;
    }

    // Reuse an already in-flight background prefetch for this exact range instead of duplicating it.
    if (inFlightPrefetch && inFlightPrefetch.range === range) {
        await fetchTask.run(async ({ isCurrent }) => {
            const prefetched = await inFlightPrefetch?.promise;
            if (!prefetched && isCurrent() && !snapshotsByRange.value[range]) {
                errorMessage.value = "Failed to load Railway metrics for this range.";
            }
        });
        return;
    }

    await fetchTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch(`/api/admin/railway?range=${range}&refresh=0`, { signal });
            if (handleAuthFailure(res) || !isCurrent()) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = "Failed to load Railway metrics for this range.";
                return;
            }
            const data = (await res.json()) as RailwayCostSnapshot;
            if (isCurrent() && data.range === range) {
                storeSnapshot(data);
            }
        } catch {
            if (isCurrent()) {
                errorMessage.value = "Failed to load Railway metrics for this range.";
            }
        }
    });
}

async function loadInitial(): Promise<void> {
    const range = selectedRange.value;
    const hasFreshRange =
        Boolean(snapshotsByRange.value[range]?.metrics.length) &&
        adminClientCache.isRailwayFresh(range, COST_CACHE_TTL_MS);
    const hasUsage30d = Boolean(overview.value?.overview?.usage_30d);
    const needOverview = !overview.value && !adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS);
    const needFallbackGuilds =
        !hasUsage30d &&
        Boolean(overview.value?.overview) &&
        (!guilds30d.value || !adminClientCache.isGuildsFresh("30d", COST_CACHE_TTL_MS));

    if (hasFreshRange && !needOverview && !needFallbackGuilds) {
        return;
    }

    await fetchTask.run(async ({ signal, isCurrent }) => {
        try {
            const [rwRes, ovRes, guildsRes] = await Promise.all([
                hasFreshRange
                    ? Promise.resolve(null)
                    : fetch(`/api/admin/railway?range=${range}&refresh=0`, { signal }),
                needOverview ? fetch("/api/admin/overview", { signal }) : Promise.resolve(null),
                needFallbackGuilds
                    ? fetch("/api/admin/guilds?range=30d&limit=200", { signal })
                    : Promise.resolve(null),
            ]);
            for (const res of [rwRes, ovRes, guildsRes]) {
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
                    storeSnapshot(data);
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
    const sibling: CostRange = range === "24h" ? "7d" : "24h";
    errorMessage.value = null;
    prefetchController?.abort();
    inFlightPrefetch = null;

    await fetchTask.run(async ({ signal, isCurrent }) => {
        try {
            const [rwRes, ovRes] = await Promise.all([
                fetch(`/api/admin/railway?range=${range}&refresh=1`, { signal }),
                fetch("/api/admin/overview?refresh=1", { signal }),
            ]);
            for (const res of [rwRes, ovRes]) {
                if (handleAuthFailure(res)) {
                    return;
                }
            }
            if (!isCurrent()) {
                return;
            }
            if (!rwRes.ok) {
                errorMessage.value = "Failed to refresh Railway billing and metrics.";
            } else {
                const data = (await rwRes.json()) as RailwayCostSnapshot;
                if (isCurrent() && data.range === range) {
                    adminClientCache.clearRailway(sibling);
                    snapshotsByRange.value = { [range]: data };
                    storeSnapshot(data);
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
                errorMessage.value = "Failed to refresh Railway billing and metrics.";
            }
        }
    });
}

if (import.meta.client) {
    void loadInitial();
}

onBeforeUnmount(() => {
    prefetchController?.abort();
});

// Active range snapshot strictly drives CPU/Memory charts so 24h can NEVER display 7d data.
const activeRangeSnapshot = computed<RailwayCostSnapshot | null>(
    () => snapshotsByRange.value[selectedRange.value] ?? null,
);

// Range-independent billing/volume/deployment summary falls back cleanly to summary/sibling cache.
const railway = computed<RailwayCostSnapshot | null>(
    () =>
        activeRangeSnapshot.value ??
        snapshotsByRange.value["24h"] ??
        snapshotsByRange.value["7d"] ??
        railwaySummary.value,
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

const costPer1kRequests = computed(() => {
    const reqs = total30dStats.value.requests;
    if (!railway.value?.available || reqs <= 0) {
        return null;
    }
    return (railway.value.estimated_monthly_usd / reqs) * 1000;
});

const costPerVcHour = computed(() => {
    const hrs = total30dStats.value.vcHours;
    if (!railway.value?.available || hrs <= 0.05) {
        return null;
    }
    return railway.value.estimated_monthly_usd / hrs;
});

function seriesByMeasurement(measurement: string) {
    return (
        activeRangeSnapshot.value?.metrics.find((m) => m.measurement === measurement)?.points ?? []
    );
}

const cpuPoints = computed(() => seriesByMeasurement("CPU_USAGE"));
const memPoints = computed(() => seriesByMeasurement("MEMORY_USAGE_GB"));

const cpuLabels = computed(() =>
    cpuPoints.value.map((p) => formatShortTime(p.ts, selectedRange.value)),
);
const cpuSeries = computed<ChartSeries[]>(() => [
    {
        id: "cpu",
        label: "vCPU",
        color: "var(--chart-1)",
        values: cpuPoints.value.map((p) => p.value),
    },
]);

const memLabels = computed(() =>
    memPoints.value.map((p) => formatShortTime(p.ts, selectedRange.value)),
);
const memSeries = computed<ChartSeries[]>(() => [
    {
        id: "mem",
        label: "GB",
        color: "var(--chart-1)",
        values: memPoints.value.map((p) => p.value),
    },
]);

function formatUsageValue(value: number): string {
    if (value < 100 && !Number.isInteger(value)) {
        return value.toFixed(2);
    }
    return formatNumber(value);
}

const deploymentHealthy = computed(
    () => railway.value?.latest_deployment?.status.toUpperCase() === "SUCCESS",
);

const planLabel = computed(() => formatRailwayPlan(railway.value?.billing?.plan));

const monthlyRunRateDetail = computed(() => {
    const billing = railway.value?.billing;
    if (!billing) {
        return "Monthly run-rate";
    }
    const base = formatRunRateWindow(billing.observed_hours);
    if (typeof billing.included_credit_usd === "number" && billing.included_credit_usd > 0) {
        return `${base} · $${billing.included_credit_usd} credit`;
    }
    return base;
});

const cycleRangeDetail = computed(() => {
    const billing = railway.value?.billing;
    return formatCycleRangeUtc(billing?.cycle_start, billing?.cycle_end) ?? "Current billing cycle";
});

const cycleForecastMeta = computed(() => {
    const billing = railway.value?.billing;
    if (!railway.value?.available || !billing?.cycle_end) {
        return undefined;
    }
    return `Est. ${formatUsd(billing.cycle_forecast_usd)}`;
});

const railwayPending = computed(() => fetchTask.loading.value && railway.value === null);
const chartsPending = computed(
    () =>
        fetchTask.loading.value &&
        (activeRangeSnapshot.value === null || activeRangeSnapshot.value.metrics.length === 0),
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
            <SegmentedControl
                :model-value="selectedRange"
                :options="rangeOptions"
                label="Time range"
                @update:model-value="selectRange($event)"
                @hover="handleRangeHover($event)"
            />
        </template>

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            :description="errorMessage"
            class="mb-6"
        />

        <UAlert
            v-else-if="railway && !railway.configured"
            color="neutral"
            variant="outline"
            title="Railway not configured."
            description="Set RAILWAY_API_TOKEN and RAILWAY_PROJECT_ID to load billing and service metrics."
            class="mb-6 bg-white dark:bg-neutral-950"
        />

        <UAlert
            v-else-if="railway?.error"
            color="warning"
            variant="subtle"
            title="Partial Railway data."
            :description="railway.error"
            class="mb-6"
        />

        <StatGrid :cols="4">
            <StatCard
                label="Est. monthly"
                :value="railway?.available ? formatUsd(railway.estimated_monthly_usd) : '-'"
                :meta="planLabel"
                :detail="monthlyRunRateDetail"
            />
            <StatCard
                label="Current cycle"
                :value="railway?.available ? formatUsd(railway.current_cycle_usd) : '-'"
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

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-3">
            <section
                class="rounded-xl border border-neutral-200 bg-white p-5 lg:col-span-2 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <h2 class="mb-4 text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Resource breakdown
                </h2>

                <USkeleton
                    v-if="railwayPending"
                    class="h-40 w-full rounded-lg"
                    aria-hidden="true"
                />

                <UEmpty
                    v-else-if="!railway || railway.breakdown.length === 0"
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
                                <th class="pb-2.5 pr-4 font-medium">Resource</th>
                                <th class="pb-2.5 pr-4 text-right font-medium">Usage (cycle)</th>
                                <th class="pb-2.5 text-right font-medium">Est. monthly</th>
                            </tr>
                        </thead>
                        <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                            <tr v-for="row in railway.breakdown" :key="row.measurement">
                                <td class="py-3 pr-4 font-medium text-neutral-950 dark:text-white">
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
                        <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                            Volume (/data)
                        </h2>
                        <span
                            v-if="railway?.volume"
                            class="text-[13px] font-medium tabular-nums"
                            :class="
                                railway.volume.usage_ratio > 0.85
                                    ? 'text-amber-600 dark:text-amber-400'
                                    : 'text-neutral-500 dark:text-neutral-400'
                            "
                        >
                            {{ formatPercent(railway.volume.usage_ratio) }}
                        </span>
                    </div>

                    <USkeleton
                        v-if="railwayPending"
                        class="h-12 w-full rounded-lg"
                        aria-hidden="true"
                    />
                    <template v-else-if="railway?.volume">
                        <p
                            class="text-[22px] font-semibold leading-none tracking-[-0.025em] tabular-nums text-neutral-950 dark:text-white"
                        >
                            {{ formatNumber(railway.volume.current_size_mb) }}
                            <span
                                class="text-[14px] font-normal text-neutral-500 dark:text-neutral-400"
                            >
                                / {{ formatNumber(railway.volume.size_mb) }} MB
                            </span>
                        </p>
                        <UProgress
                            :model-value="
                                Math.min(100, Math.round(railway.volume.usage_ratio * 1000) / 10)
                            "
                            :max="100"
                            :color="railway.volume.usage_ratio > 0.85 ? 'warning' : 'neutral'"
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
                    <h2 class="mb-3 text-[14px] font-semibold text-neutral-950 dark:text-white">
                        Deployment
                    </h2>

                    <USkeleton
                        v-if="railwayPending"
                        class="h-24 w-full rounded-lg"
                        aria-hidden="true"
                    />
                    <dl v-else-if="railway?.latest_deployment" class="space-y-2 text-[13px]">
                        <div class="flex items-center justify-between gap-2">
                            <dt class="text-neutral-500 dark:text-neutral-400">Status</dt>
                            <dd
                                class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white"
                            >
                                <span
                                    class="h-1.5 w-1.5 rounded-full"
                                    :class="deploymentHealthy ? 'bg-emerald-500' : 'bg-amber-500'"
                                />
                                <span>{{
                                    formatDeploymentStatus(railway.latest_deployment.status)
                                }}</span>
                            </dd>
                        </div>
                        <div class="flex items-center justify-between gap-2">
                            <dt class="text-neutral-500 dark:text-neutral-400">Deployed</dt>
                            <dd class="tabular-nums text-neutral-950 dark:text-white">
                                {{ formatDateTime(railway.latest_deployment.created_at) }}
                            </dd>
                        </div>
                        <div class="flex items-center justify-between gap-2">
                            <dt class="text-neutral-500 dark:text-neutral-400">Region</dt>
                            <dd class="truncate text-neutral-950 dark:text-white">
                                {{ railway.latest_deployment.region ?? "asia-southeast1-eqsg3a" }}
                            </dd>
                        </div>
                        <div class="flex items-center justify-between gap-2">
                            <dt class="text-neutral-500 dark:text-neutral-400">Web</dt>
                            <dd class="text-neutral-950 dark:text-white">Cloudflare Workers</dd>
                        </div>
                    </dl>
                    <p v-else class="text-[13px] text-neutral-500 dark:text-neutral-400">
                        Deployment status unavailable
                    </p>
                </div>
            </section>
        </div>

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
            <LineChart
                title="CPU"
                :labels="cpuLabels"
                :series="cpuSeries"
                unit="vCPU"
                :loading="chartsPending"
            />
            <LineChart
                title="Memory"
                :labels="memLabels"
                :series="memSeries"
                unit="GB"
                :loading="chartsPending"
            />
        </div>
    </AdminPanel>
</template>
