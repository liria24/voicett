<script setup lang="ts">
import type { ChartKpiItem, ChartReferenceLine, ChartTooltipNote } from "~~/shared/types/dashboard";
import type { RailwayCostSnapshot } from "~~/shared/types/railway";
import type { CoreCostDriver } from "~~/shared/utils/cost-summary";
import {
    formatDateTime,
    formatDeploymentStatus,
    formatNumber,
    formatPercent,
    formatRailwayPlan,
    formatUsd,
} from "~~/shared/utils/format";

import type { ChartSeries, ChartVerticalMarker } from "~/components/LineChart.vue";
import { CORE_CHART_MODE_OPTIONS } from "~/composables/useCostData";
import type { CoreChartMode } from "~/composables/useCostData";

const props = defineProps<{
    core: RailwayCostSnapshot | null;
    timeZone: string;
    sectionMeta: string;
    deploymentHealthy: boolean;
    recentDeploys30d: number;
    pending: boolean;
    chartPending: boolean;
    costDrivers: { totalUsd: number; drivers: readonly CoreCostDriver[] };
    chartMode: CoreChartMode;
    chartTitle: string;
    chartSubtitle: string;
    chartLabels: string[];
    chartTooltipLabels: string[];
    chartSeries: ChartSeries[];
    chartRightUnit?: string;
    chartLeftAxisPrefix?: string;
    chartKpis: readonly ChartKpiItem[];
    chartReferenceLines: readonly ChartReferenceLine[];
    chartTooltipFootnotes: readonly (readonly ChartTooltipNote[] | null)[];
    deployMarkers: ChartVerticalMarker[];
}>();

const emit = defineEmits<{
    "update:chartMode": [value: CoreChartMode];
}>();

function formatUsageValue(value: number): string {
    if (value < 100 && !Number.isInteger(value)) {
        return value.toFixed(2);
    }
    return formatNumber(value);
}

const planLabel = computed(() => formatRailwayPlan(props.core?.billing?.plan));
const includedCreditUsd = computed(() => {
    const raw = props.core?.billing?.included_credit_usd;
    return typeof raw === "number" && raw > 0 ? raw : 0;
});
const hasBasePlan = computed(() => (props.core?.base_plan_usd ?? 0) > 0);
const showBilledColumns = computed(() => hasBasePlan.value);

const creditUsageRatio = computed(() => {
    if (!props.core?.available || includedCreditUsd.value <= 0) {
        return 0;
    }
    return props.core.metered_monthly_usd / includedCreditUsd.value;
});

const creditProgressColor = computed<"neutral" | "warning" | "error">(() => {
    if (creditUsageRatio.value >= 1) {
        return "error";
    }
    if (creditUsageRatio.value >= 0.85) {
        return "warning";
    }
    return "neutral";
});

const driverByMeasurement = computed(() => {
    const map = new Map<string, CoreCostDriver>();
    for (const driver of props.costDrivers.drivers) {
        map.set(driver.measurement, driver);
    }
    return map;
});

const volumeFreeMb = computed<number | null>(() => {
    const vol = props.core?.volume;
    if (!vol) {
        return null;
    }
    return Math.max(0, Math.round(vol.size_mb) - Math.round(vol.current_size_mb));
});
</script>

<template>
    <div class="mt-8">
        <div class="mb-3 flex flex-wrap items-baseline justify-between gap-2">
            <h2
                class="text-[16px]/6 font-semibold tracking-[-0.02em] text-neutral-950 dark:text-white"
            >
                Core
            </h2>
            <span class="text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400">
                {{ sectionMeta || "\u00A0" }}
            </span>
        </div>

        <section
            class="flex flex-col rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex flex-wrap items-baseline justify-between gap-2">
                <h3 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                    Usage &amp; billing
                </h3>
                <span
                    v-if="!pending && core?.available && core.metered_monthly_usd > 0"
                    class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    {{ formatUsd(core.metered_monthly_usd) }}/mo metered
                </span>
            </div>

            <USkeleton v-if="pending" class="h-44 w-full rounded-lg" aria-hidden="true" />

            <AdminEmptyState
                v-else-if="!core || core.breakdown.length === 0"
                figure="drawer"
                description="No billing data."
                padding-class="py-8"
            />

            <template v-else>
                <AdminTable>
                    <thead>
                        <tr>
                            <th class="pr-3 sm:pr-4">Resource</th>
                            <th class="pr-3 text-right sm:pr-4">Usage (cycle)</th>
                            <th
                                v-if="showBilledColumns"
                                class="hidden pr-4 text-right sm:table-cell"
                            >
                                Metered / mo
                            </th>
                            <th class="text-right">Est. monthly</th>
                        </tr>
                    </thead>
                    <tbody>
                        <tr v-if="showBilledColumns">
                            <td
                                class="whitespace-nowrap py-3 pr-3 font-medium text-neutral-950 sm:pr-4 dark:text-white"
                            >
                                Base plan{{ planLabel ? ` (${planLabel})` : "" }}
                            </td>
                            <td
                                class="whitespace-nowrap py-3 pr-3 text-right text-[13px]/5 text-neutral-600 sm:pr-4 dark:text-neutral-300"
                            >
                                Active
                            </td>
                            <td
                                class="hidden whitespace-nowrap py-3 pr-4 text-right text-[13px]/5 tabular-nums text-neutral-500 sm:table-cell dark:text-neutral-400"
                            >
                                {{
                                    includedCreditUsd > 0
                                        ? `${formatUsd(includedCreditUsd)} credit`
                                        : "Subscription"
                                }}
                            </td>
                            <td
                                class="whitespace-nowrap py-3 text-right font-medium tabular-nums text-neutral-950 dark:text-white"
                            >
                                {{ formatUsd(core.base_plan_usd) }}
                            </td>
                        </tr>

                        <tr v-for="row in core.breakdown" :key="row.measurement">
                            <td
                                class="whitespace-nowrap py-3 pr-3 font-medium text-neutral-950 sm:pr-4 dark:text-white"
                            >
                                <div class="inline-flex items-center gap-2">
                                    <span
                                        v-if="driverByMeasurement.get(row.measurement)"
                                        class="size-1.5 shrink-0 rounded-full"
                                        :style="{
                                            backgroundColor: driverByMeasurement.get(
                                                row.measurement,
                                            )!.color,
                                        }"
                                        aria-hidden="true"
                                    />
                                    <span>{{ row.label }}</span>
                                </div>
                                <p
                                    v-if="showBilledColumns"
                                    class="mt-0.5 text-[12px]/4 font-normal tabular-nums text-neutral-500 sm:hidden dark:text-neutral-400"
                                >
                                    {{ formatUsd(row.estimated_usd) }} metered<template
                                        v-if="driverByMeasurement.get(row.measurement)"
                                    >
                                        ({{ driverByMeasurement.get(row.measurement)!.shareLabel }})
                                    </template>
                                </p>
                            </td>
                            <td
                                class="whitespace-nowrap py-3 pr-3 text-right text-[13px]/5 tabular-nums text-neutral-600 sm:pr-4 dark:text-neutral-300"
                            >
                                {{ formatUsageValue(row.current_value) }} {{ row.unit }}
                            </td>
                            <td
                                v-if="showBilledColumns"
                                class="hidden whitespace-nowrap py-3 pr-4 text-right text-[13px]/5 tabular-nums sm:table-cell"
                            >
                                <span class="text-neutral-700 dark:text-neutral-300">
                                    {{ formatUsd(row.estimated_usd) }}
                                </span>
                                <span
                                    v-if="costDrivers.drivers.length > 0"
                                    class="ml-1.5 inline-block w-9 text-right text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    {{
                                        driverByMeasurement.get(row.measurement)?.shareLabel ?? "0%"
                                    }}
                                </span>
                            </td>
                            <td
                                class="whitespace-nowrap py-3 text-right tabular-nums"
                                :class="
                                    showBilledColumns
                                        ? 'text-[13px]/5 text-neutral-500 dark:text-neutral-400'
                                        : 'font-medium text-neutral-950 dark:text-white'
                                "
                            >
                                {{
                                    showBilledColumns
                                        ? includedCreditUsd > 0
                                            ? core.overage_monthly_usd > 0
                                                ? "Metered"
                                                : "In credit"
                                            : formatUsd(row.estimated_usd)
                                        : formatUsd(row.estimated_usd)
                                }}
                                <span
                                    v-if="!showBilledColumns && costDrivers.drivers.length > 0"
                                    class="ml-1.5 inline-block w-9 text-right text-[12px]/4 font-normal text-neutral-500 dark:text-neutral-400"
                                >
                                    {{
                                        driverByMeasurement.get(row.measurement)?.shareLabel ?? "0%"
                                    }}
                                </span>
                            </td>
                        </tr>

                        <tr v-if="showBilledColumns && core.overage_monthly_usd > 0">
                            <td
                                class="whitespace-nowrap py-3 pr-3 font-medium text-rose-700 sm:pr-4 dark:text-rose-400"
                            >
                                Credit overage
                            </td>
                            <td
                                class="whitespace-nowrap py-3 pr-3 text-right text-[13px]/5 tabular-nums text-neutral-600 sm:pr-4 dark:text-neutral-300"
                            >
                                Above {{ formatUsd(includedCreditUsd) }}
                            </td>
                            <td
                                class="hidden whitespace-nowrap py-3 pr-4 text-right text-[13px]/5 tabular-nums text-neutral-500 sm:table-cell dark:text-neutral-400"
                            >
                                {{ formatUsd(core.metered_monthly_usd) }} total
                            </td>
                            <td
                                class="whitespace-nowrap py-3 text-right font-medium tabular-nums text-rose-700 dark:text-rose-400"
                            >
                                +{{ formatUsd(core.overage_monthly_usd) }}
                            </td>
                        </tr>
                    </tbody>
                </AdminTable>

                <div v-if="includedCreditUsd > 0" class="mt-4">
                    <div class="border-t border-neutral-100 pt-4 dark:border-neutral-900">
                        <div class="mb-1.5 flex items-baseline justify-between gap-2 text-[13px]/5">
                            <span class="text-neutral-600 dark:text-neutral-300">
                                Included credit usage (est. monthly)
                            </span>
                            <span class="whitespace-nowrap tabular-nums">
                                <span class="font-medium text-neutral-950 dark:text-white">
                                    {{ formatUsd(core.metered_monthly_usd) }}
                                </span>
                                <span class="text-neutral-500 dark:text-neutral-400">
                                    / {{ formatUsd(includedCreditUsd) }} ({{
                                        formatPercent(creditUsageRatio, 0)
                                    }})
                                </span>
                            </span>
                        </div>
                        <UProgress
                            :model-value="Math.min(100, Math.round(creditUsageRatio * 1000) / 10)"
                            :max="100"
                            :color="creditProgressColor"
                            size="sm"
                            :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                        />
                    </div>
                </div>
            </template>
        </section>

        <div class="mt-6 grid grid-cols-1 gap-6 md:grid-cols-2">
            <section
                class="rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="mb-3.5 flex items-baseline justify-between gap-2">
                    <h3 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                        Volume (/data)
                    </h3>
                    <span
                        v-if="core?.volume"
                        class="text-[13px]/5 font-medium tabular-nums"
                        :class="
                            core.volume.usage_ratio > 0.85
                                ? 'text-amber-700 dark:text-amber-400'
                                : 'text-neutral-500 dark:text-neutral-400'
                        "
                    >
                        {{ formatPercent(core.volume.usage_ratio) }}
                    </span>
                </div>

                <USkeleton v-if="pending" class="h-12 w-full rounded-lg" aria-hidden="true" />
                <template v-else-if="core?.volume">
                    <div class="flex flex-wrap items-baseline justify-between gap-2 tabular-nums">
                        <p class="flex items-baseline gap-1.5">
                            <span
                                class="text-trim text-[22px] font-semibold leading-none tracking-tight text-neutral-950 dark:text-white"
                            >
                                {{ formatNumber(core.volume.current_size_mb) }}
                            </span>
                            <span
                                class="text-[14px]/5 font-normal text-neutral-500 dark:text-neutral-400"
                            >
                                / {{ formatNumber(core.volume.size_mb) }} MB
                            </span>
                        </p>
                        <span
                            v-if="volumeFreeMb !== null"
                            class="text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                        >
                            {{ formatNumber(volumeFreeMb) }} MB free
                        </span>
                    </div>
                    <UProgress
                        :model-value="
                            Math.min(100, Math.round(core.volume.usage_ratio * 1000) / 10)
                        "
                        :max="100"
                        :color="core.volume.usage_ratio > 0.85 ? 'warning' : 'neutral'"
                        size="sm"
                        class="mt-3.5"
                        :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                    />
                </template>
                <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                    Not configured
                </p>
            </section>

            <section
                class="rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="mb-3.5 flex items-baseline justify-between gap-2">
                    <h3 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                        Deployment
                    </h3>
                    <span
                        v-if="!pending && core?.latest_deployment"
                        class="inline-flex items-center gap-1.5 whitespace-nowrap text-[13px]/5 font-medium text-neutral-950 dark:text-white"
                    >
                        <span
                            class="size-1.5 shrink-0 rounded-full"
                            :class="deploymentHealthy ? 'bg-emerald-500' : 'bg-amber-500'"
                            aria-hidden="true"
                        />
                        <span>
                            {{ formatDeploymentStatus(core.latest_deployment.status) }}
                        </span>
                    </span>
                </div>

                <USkeleton v-if="pending" class="h-12 w-full rounded-lg" aria-hidden="true" />
                <dl v-else-if="core?.latest_deployment" class="space-y-2 text-[13px]/5">
                    <div class="flex items-center justify-between gap-2">
                        <dt class="text-neutral-500 dark:text-neutral-400">Deployed</dt>
                        <dd class="whitespace-nowrap tabular-nums text-neutral-950 dark:text-white">
                            {{ formatDateTime(core.latest_deployment.created_at, timeZone) }}
                        </dd>
                    </div>
                    <div
                        v-if="recentDeploys30d > 0"
                        class="flex items-center justify-between gap-2"
                    >
                        <dt class="text-neutral-500 dark:text-neutral-400">Recent (30d)</dt>
                        <dd class="whitespace-nowrap tabular-nums text-neutral-950 dark:text-white">
                            {{ formatNumber(recentDeploys30d) }}
                            {{ recentDeploys30d === 1 ? "deploy" : "deploys" }}
                        </dd>
                    </div>
                    <div
                        v-if="core.latest_deployment.region"
                        class="flex items-center justify-between gap-2"
                    >
                        <dt class="text-neutral-500 dark:text-neutral-400">Region</dt>
                        <dd class="truncate text-neutral-950 dark:text-white">
                            {{ core.latest_deployment.region }}
                        </dd>
                    </div>
                </dl>
                <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                    Deployment status unavailable
                </p>
            </section>
        </div>

        <div class="mt-6">
            <LineChart
                :title="chartTitle"
                :subtitle="chartSubtitle"
                :labels="chartLabels"
                :tooltip-labels="chartTooltipLabels"
                :series="chartSeries"
                :unit="chartMode === 'cost' ? '/mo' : 'vCPU'"
                :right-unit="chartRightUnit"
                :left-axis-prefix="chartLeftAxisPrefix"
                :compact-ticks="true"
                :kpis="chartKpis"
                :expected-kpis="3"
                :reference-lines="chartReferenceLines"
                :tooltip-footnotes="chartTooltipFootnotes"
                :markers="deployMarkers"
                marker-legend-label="Deploy"
                :aspect-width="1040"
                :height="240"
                :loading="chartPending"
            >
                <template #controls>
                    <SegmentedControl
                        :model-value="chartMode"
                        :options="CORE_CHART_MODE_OPTIONS"
                        label="Core chart view"
                        size="xs"
                        @update:model-value="emit('update:chartMode', $event)"
                    />
                </template>
            </LineChart>
        </div>
    </div>
</template>
