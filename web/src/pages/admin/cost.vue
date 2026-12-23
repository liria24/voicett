<script setup lang="ts">
import { computed, ref } from "vue";
import AdminShell from "../../components/AdminShell.vue";
import LineChart, { type ChartSeries } from "../../components/LineChart.vue";
import StatCard from "../../components/StatCard.vue";
import type { OverviewEnvelope, OwnerProfile } from "../../types/dashboard";
import type { RailwayCostSnapshot } from "../../types/railway";
import type { AdminGuildsResponse } from "../../types/voicett";
import {
    formatClockTime,
    formatDateTime,
    formatDeploymentStatus,
    formatNumber,
    formatPercent,
    formatShortTime,
    formatUsd,
} from "../../utils/format";

const props = defineProps<{
    owner: OwnerProfile;
    initialRailway: RailwayCostSnapshot;
    initialOverview: OverviewEnvelope;
    initialGuilds30d: AdminGuildsResponse | null;
}>();

const selectedRange = ref<"24h" | "7d">("24h");
const railway = ref<RailwayCostSnapshot>(props.initialRailway);
const overview = ref<OverviewEnvelope>(props.initialOverview);
const guilds30d = ref<AdminGuildsResponse | null>(props.initialGuilds30d);
const loading = ref(false);

const ranges: Array<"24h" | "7d"> = ["24h", "7d"];

async function fetchCost(range: "24h" | "7d", forceRefresh = false): Promise<void> {
    selectedRange.value = range;
    loading.value = true;
    try {
        const res = await fetch(
            `/api/admin/railway?range=${range}&refresh=${forceRefresh ? "1" : "0"}`,
        );
        if (res.ok) {
            railway.value = (await res.json()) as RailwayCostSnapshot;
        }
    } finally {
        loading.value = false;
    }
}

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
    if (!railway.value.available || reqs <= 0) {
        return null;
    }
    return (railway.value.estimated_monthly_usd / reqs) * 1000;
});

const costPerVcHour = computed(() => {
    const hrs = total30dStats.value.vcHours;
    if (!railway.value.available || hrs <= 0.05) {
        return null;
    }
    return railway.value.estimated_monthly_usd / hrs;
});

function seriesByMeasurement(measurement: string) {
    return railway.value.metrics.find((m) => m.measurement === measurement)?.points ?? [];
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
        fill: true,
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
        fill: true,
    },
]);

function formatUsageValue(value: number): string {
    if (value < 100 && !Number.isInteger(value)) {
        return value.toFixed(2);
    }
    return formatNumber(value);
}

const deploymentHealthy = computed(
    () => railway.value.latest_deployment?.status.toUpperCase() === "SUCCESS",
);
</script>

<template>
    <AdminShell
        :owner="props.owner"
        active-path="/admin/cost"
        title="Cost"
        :loading="loading"
        :last-updated="formatClockTime(railway.fetched_at)"
        @refresh="fetchCost(selectedRange, true)"
    >
        <template #controls>
            <div
                role="group"
                aria-label="Time range"
                class="inline-flex h-8 items-center rounded-lg border border-neutral-200 bg-white p-0.5 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <button
                    v-for="r in ranges"
                    :key="r"
                    type="button"
                    class="h-full rounded-md px-2.5 text-[13px] font-medium tabular-nums transition-colors duration-150"
                    :class="
                        selectedRange === r
                            ? 'bg-neutral-950 text-white dark:bg-white dark:text-neutral-950'
                            : 'text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white'
                    "
                    @click="fetchCost(r, false)"
                >
                    {{ r }}
                </button>
            </div>
        </template>

        <div
            v-if="!railway.configured"
            role="status"
            class="mb-6 rounded-xl border border-neutral-200 bg-white px-4 py-3 text-[13px] text-neutral-600 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-400"
        >
            <span class="font-medium text-neutral-950 dark:text-white">Railway not configured.</span>
            <span class="ml-1.5">
                Set RAILWAY_API_TOKEN and RAILWAY_PROJECT_ID to load billing and service metrics.
            </span>
        </div>

        <div
            v-else-if="railway.error"
            role="alert"
            class="mb-6 rounded-xl border border-amber-200 bg-amber-50 px-4 py-3 text-[13px] text-amber-800 dark:border-amber-900/70 dark:bg-amber-950/40 dark:text-amber-300"
        >
            <span class="font-medium">Partial Railway data.</span>
            <span class="ml-1.5">{{ railway.error }}</span>
        </div>

        <div
            class="grid grid-cols-1 gap-px overflow-hidden rounded-xl border border-neutral-200 bg-neutral-200 sm:grid-cols-2 lg:grid-cols-4 dark:border-neutral-800 dark:bg-neutral-800"
        >
            <StatCard
                label="Est. monthly"
                :value="railway.available ? formatUsd(railway.estimated_monthly_usd) : '-'"
                detail="Railway projection"
            />
            <StatCard
                label="Month to date"
                :value="railway.available ? formatUsd(railway.current_cycle_usd) : '-'"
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
        </div>

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-3">
            <section
                class="rounded-xl border border-neutral-200 bg-white p-5 lg:col-span-2 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <h2 class="mb-4 text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Resource breakdown
                </h2>

                <div
                    v-if="railway.breakdown.length === 0"
                    class="py-8 text-center text-[13px] text-neutral-500 dark:text-neutral-400"
                >
                    No billing data.
                </div>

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
                            v-if="railway.volume"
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

                    <template v-if="railway.volume">
                        <p class="text-[22px] font-semibold leading-none tracking-[-0.025em] tabular-nums text-neutral-950 dark:text-white">
                            {{ formatNumber(railway.volume.current_size_mb) }}
                            <span class="text-[14px] font-normal text-neutral-500 dark:text-neutral-400">
                                / {{ formatNumber(railway.volume.size_mb) }} MB
                            </span>
                        </p>
                        <div class="mt-3 h-1.5 w-full overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900">
                            <div
                                class="h-full rounded-full transition-[width] duration-200"
                                :class="
                                    railway.volume.usage_ratio > 0.85
                                        ? 'bg-amber-500'
                                        : 'bg-neutral-950 dark:bg-white'
                                "
                                :style="{ width: `${Math.min(100, railway.volume.usage_ratio * 100).toFixed(1)}%` }"
                            />
                        </div>
                    </template>
                    <p v-else class="text-[13px] text-neutral-500 dark:text-neutral-400">
                        Not configured
                    </p>
                </div>

                <div class="mt-6 border-t border-neutral-200 pt-5 dark:border-neutral-800">
                    <h2 class="mb-3 text-[14px] font-semibold text-neutral-950 dark:text-white">
                        Deployment
                    </h2>

                    <dl v-if="railway.latest_deployment" class="space-y-2 text-[13px]">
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
                        Unavailable · Bot {{ overview.online ? "online" : "offline" }}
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
            />
            <LineChart
                title="Memory"
                :labels="memLabels"
                :series="memSeries"
                unit="GB"
            />
        </div>
    </AdminShell>
</template>
