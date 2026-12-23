<script setup lang="ts">
import type { Deferred } from "@void/vue";
import { computed, onBeforeUnmount, ref, watch } from "vue";
import AdminPanel from "../../components/AdminPanel.vue";
import LineChart, { type ChartSeries } from "../../components/LineChart.vue";
import SegmentedControl, { type SegmentedOption } from "../../components/SegmentedControl.vue";
import StatCard from "../../components/StatCard.vue";
import StatGrid from "../../components/StatGrid.vue";
import { useAbortableTask } from "../../composables/useAbortableTask";
import { useDeferredCached } from "../../composables/useDeferredCached";
import type { RailwayCostSnapshot } from "../../types/railway";
import type { AdminGuildsResponse } from "../../types/voicett";
import { adminClientCache } from "../../utils/admin-cache";
import {
    formatClockTime,
    formatDateTime,
    formatDeploymentStatus,
    formatNumber,
    formatPercent,
    formatShortTime,
    formatUsd,
} from "../../utils/format";

type CostRange = "24h" | "7d";

const COST_CACHE_TTL_MS = 120_000;

const props = defineProps<{
    initialRailway: Deferred<RailwayCostSnapshot>;
    initialGuilds30d: Deferred<AdminGuildsResponse | null>;
}>();

const selectedRange = ref<CostRange>("24h");
const errorMessage = ref<string | null>(null);

const rangeOptions: readonly SegmentedOption<CostRange>[] = [
    { value: "24h", label: "24h" },
    { value: "7d", label: "7d" },
];

const snapshotsByRange = ref<Partial<Record<CostRange, RailwayCostSnapshot>>>({
    "24h": props.initialRailway.value ?? adminClientCache.getRailway("24h") ?? undefined,
    "7d": adminClientCache.getRailway("7d") ?? undefined,
});

const { data: guilds30d } = useDeferredCached(() => props.initialGuilds30d, {
    readCache: () => adminClientCache.getGuilds("30d"),
    writeCache: (val) => adminClientCache.setGuilds("30d", val),
});

const fetchTask = useAbortableTask();
let prefetchController: AbortController | null = null;
let inFlightPrefetch: { range: CostRange; promise: Promise<RailwayCostSnapshot | null> } | null =
    null;

function storeSnapshot(snap: RailwayCostSnapshot): void {
    adminClientCache.setRailway(snap.range, snap);
    snapshotsByRange.value = {
        ...snapshotsByRange.value,
        [snap.range]: snap,
    };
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
            if (!res.ok || controller.signal.aborted) {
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

// Wait for initial 24h Railway snapshot to settle before prefetching 7d so Railway's
// core GraphQL cache is already warm and never duplicated on cold loads.
watch(
    () => props.initialRailway.value,
    (val) => {
        if (!val) {
            return;
        }
        storeSnapshot(val);
        if (typeof window !== "undefined") {
            void prefetchRange("7d");
        }
    },
    { immediate: true },
);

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
            if (!isCurrent()) {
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

async function refreshAll(): Promise<void> {
    const range = selectedRange.value;
    const sibling: CostRange = range === "24h" ? "7d" : "24h";
    errorMessage.value = null;
    prefetchController?.abort();
    inFlightPrefetch = null;

    await fetchTask.run(async ({ signal, isCurrent }) => {
        try {
            const [rwRes, guildsRes] = await Promise.all([
                fetch(`/api/admin/railway?range=${range}&refresh=1`, { signal }),
                fetch("/api/admin/guilds?range=30d&limit=200&refresh=1", { signal }),
            ]);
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
                    adminClientCache.setRailway(range, data);
                }
            }
            if (guildsRes.ok) {
                const gData = (await guildsRes.json()) as AdminGuildsResponse;
                if (isCurrent()) {
                    guilds30d.value = gData;
                    adminClientCache.setGuilds("30d", gData);
                }
            }
        } catch {
            if (isCurrent()) {
                errorMessage.value = "Failed to refresh Railway billing and metrics.";
            }
        }
    });
}

onBeforeUnmount(() => {
    prefetchController?.abort();
});

// Active range snapshot strictly drives CPU/Memory charts so 24h can NEVER display 7d data.
const activeRangeSnapshot = computed<RailwayCostSnapshot | null>(
    () => snapshotsByRange.value[selectedRange.value] ?? null,
);

// Range-independent billing/volume/deployment summary falls back cleanly to the sibling cache.
const railway = computed<RailwayCostSnapshot | null>(
    () =>
        activeRangeSnapshot.value ??
        snapshotsByRange.value["24h"] ??
        snapshotsByRange.value["7d"] ??
        null,
);

const total30dStats = computed(() => {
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

const railwayPending = computed(() => props.initialRailway.loading && railway.value === null);
const chartsPending = computed(
    () =>
        (fetchTask.loading.value || props.initialRailway.loading) &&
        (activeRangeSnapshot.value === null || activeRangeSnapshot.value.metrics.length === 0),
);
</script>

<template>
    <AdminPanel
        id="cost"
        title="Cost"
        :loading="fetchTask.loading.value || railwayPending"
        :last-updated="formatClockTime(activeRangeSnapshot?.fetched_at ?? railway?.fetched_at)"
        @refresh="refreshAll"
    >
        <template #controls>
            <SegmentedControl
                :model-value="selectedRange"
                :options="rangeOptions"
                label="Time range"
                @update:model-value="selectRange($event)"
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
                detail="Railway projection"
            />
            <StatCard
                label="Month to date"
                :value="railway?.available ? formatUsd(railway.current_cycle_usd) : '-'"
                detail="Current billing cycle"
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
                    :ui="{ root: 'py-8', description: 'text-[13px] text-neutral-500 dark:text-neutral-400' }"
                />

                <div v-else class="overflow-x-auto">
                    <table class="w-full text-left text-[14px]">
                        <thead>
                            <tr
                                class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                            >
                                <th class="pb-2.5 pr-4 font-medium">Resource</th>
                                <th class="pb-2.5 pr-4 text-right font-medium">Usage (MTD)</th>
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
                        <p class="text-[22px] font-semibold leading-none tracking-[-0.025em] tabular-nums text-neutral-950 dark:text-white">
                            {{ formatNumber(railway.volume.current_size_mb) }}
                            <span class="text-[14px] font-normal text-neutral-500 dark:text-neutral-400">
                                / {{ formatNumber(railway.volume.size_mb) }} MB
                            </span>
                        </p>
                        <UProgress
                            :model-value="Math.min(100, Math.round(railway.volume.usage_ratio * 1000) / 10)"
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
                            <dd class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white">
                                <span
                                    class="h-1.5 w-1.5 rounded-full"
                                    :class="deploymentHealthy ? 'bg-emerald-500' : 'bg-amber-500'"
                                />
                                <span>{{ formatDeploymentStatus(railway.latest_deployment.status) }}</span>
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
