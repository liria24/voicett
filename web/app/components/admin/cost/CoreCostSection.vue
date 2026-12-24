<script setup lang="ts">
import type { ChartSeries, ChartVerticalMarker } from "~/components/LineChart.vue";
import type { RailwayCostSnapshot } from "~~/shared/types/railway";
import {
    formatDateTime,
    formatDeploymentStatus,
    formatNumber,
    formatPercent,
    formatUsd,
} from "~~/shared/utils/format";

defineProps<{
    core: RailwayCostSnapshot | null;
    sectionMeta: string;
    deploymentHealthy: boolean;
    pending: boolean;
    chartPending: boolean;
    chartLabels: string[];
    chartSeries: ChartSeries[];
    deployMarkers: ChartVerticalMarker[];
}>();

function formatUsageValue(value: number): string {
    if (value < 100 && !Number.isInteger(value)) {
        return value.toFixed(2);
    }
    return formatNumber(value);
}
</script>

<template>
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
                        ? `${formatUsd(core.estimated_monthly_usd)}/mo${sectionMeta ? ` · ${sectionMeta}` : ""}`
                        : sectionMeta || "\u00A0"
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

                <USkeleton v-if="pending" class="h-40 w-full rounded-lg" aria-hidden="true" />

                <AdminEmptyState
                    v-else-if="!core || core.breakdown.length === 0"
                    description="No billing data."
                    padding-class="py-8"
                />

                <div v-else class="overflow-x-auto">
                    <table class="w-full text-left text-[14px]">
                        <thead>
                            <tr
                                class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                            >
                                <th class="whitespace-nowrap pb-2.5 pr-4 font-medium">Resource</th>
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

                    <USkeleton v-if="pending" class="h-12 w-full rounded-lg" aria-hidden="true" />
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

                    <USkeleton v-if="pending" class="h-20 w-full rounded-lg" aria-hidden="true" />
                    <dl v-else-if="core?.latest_deployment" class="space-y-2 text-[13px]">
                        <div class="flex items-center justify-between gap-2">
                            <dt class="text-neutral-500 dark:text-neutral-400">Status</dt>
                            <dd
                                class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white"
                            >
                                <span
                                    class="h-1.5 w-1.5 rounded-full"
                                    :class="deploymentHealthy ? 'bg-emerald-500' : 'bg-amber-500'"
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
                :labels="chartLabels"
                :series="chartSeries"
                unit="vCPU"
                right-unit="GB"
                :markers="deployMarkers"
                marker-legend-label="Deploy"
                :aspect-width="1040"
                :height="240"
                :loading="chartPending"
            />
        </div>
    </div>
</template>
