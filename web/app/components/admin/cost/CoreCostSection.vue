<script setup lang="ts">
import type { RailwayCostSnapshot } from "~~/shared/types/railway";
import type { CoreCostDriver } from "~~/shared/utils/cost-summary";
import { formatNumber, formatPercent, formatRailwayPlan, formatUsd } from "~~/shared/utils/format";

import { CORE_CHART_MODE_OPTIONS } from "~/composables/useCostData";
import type { CoreChartMode, CoreCostChartModel } from "~/utils/cost-view-models";

const props = withDefaults(
    defineProps<{
        core: RailwayCostSnapshot | null;
        sectionMeta: string;
        pending: boolean;
        costDrivers: { totalUsd: number; drivers: readonly CoreCostDriver[] };
        chartMode: CoreChartMode;
        chart: CoreCostChartModel;
        flush?: boolean;
    }>(),
    {
        flush: false,
    },
);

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

const driverByMeasurement = computed(() => {
    const map = new Map<string, CoreCostDriver>();
    for (const driver of props.costDrivers.drivers) {
        map.set(driver.measurement, driver);
    }
    return map;
});

const creditSegments = computed(() => {
    const credit = includedCreditUsd.value;
    if (!props.core?.available || credit <= 0 || props.costDrivers.drivers.length === 0) {
        return [];
    }
    const scaleRatio = Math.min(1, Math.max(0, props.core.metered_monthly_usd / credit));
    return props.costDrivers.drivers
        .filter((d) => d.estimatedUsd > 0)
        .map((d) => ({
            id: d.measurement,
            label: d.label,
            color: d.color,
            widthPct: Math.max(0.5, d.shareRatio * scaleRatio * 100),
            tooltip: `${d.label}: ${formatUsd(d.estimatedUsd)} · ${d.shareLabel} of metered`,
        }));
});

const breakdownMeta = computed(() => {
    if (planLabel.value && includedCreditUsd.value > 0) {
        const creditStr = Number.isInteger(includedCreditUsd.value)
            ? `$${includedCreditUsd.value}`
            : formatUsd(includedCreditUsd.value);
        return `${planLabel.value} · ${creditStr} credit`;
    }
    if (!props.pending && props.core?.available && props.core.metered_monthly_usd > 0) {
        return `${formatUsd(props.core.metered_monthly_usd)}/mo metered`;
    }
    return props.sectionMeta || undefined;
});
</script>

<template>
    <div
        class="grid grid-cols-1 divide-y divide-neutral-200 xl:grid-cols-[minmax(360px,460px)_minmax(0,1fr)] xl:divide-x xl:divide-y-0 dark:divide-neutral-800"
    >
        <!-- Left pane: Billing breakdown + integrated credit bar -->
        <AdminCard title="Billing breakdown" :meta="breakdownMeta" :flat="props.flush">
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
                            <th class="pr-3">Resource</th>
                            <th class="pr-3 text-right">Usage</th>
                            <th class="text-right">
                                {{ showBilledColumns ? "Metered" : "Est. monthly" }}
                            </th>
                        </tr>
                    </thead>
                    <tbody>
                        <tr v-if="showBilledColumns">
                            <td
                                class="whitespace-nowrap py-2.5 pr-3 font-medium text-neutral-950 dark:text-white"
                            >
                                Base plan{{ planLabel ? ` (${planLabel})` : "" }}
                            </td>
                            <td
                                class="whitespace-nowrap py-2.5 pr-3 text-right font-mono text-[12.5px]/5 text-neutral-500 dark:text-neutral-400"
                            >
                                {{
                                    includedCreditUsd > 0
                                        ? `${formatUsd(includedCreditUsd)} credit`
                                        : "Active"
                                }}
                            </td>
                            <td
                                class="whitespace-nowrap py-2.5 text-right font-mono text-[12.5px]/5 font-medium tabular-nums text-neutral-950 dark:text-white"
                            >
                                {{ formatUsd(core.base_plan_usd) }}
                            </td>
                        </tr>

                        <tr v-for="row in core.breakdown" :key="row.measurement">
                            <td
                                class="whitespace-nowrap py-2.5 pr-3 font-medium text-neutral-950 dark:text-white"
                            >
                                <div class="inline-flex items-center gap-2">
                                    <span
                                        v-if="driverByMeasurement.get(row.measurement)"
                                        class="size-2 shrink-0 rounded-full"
                                        :style="{
                                            backgroundColor: driverByMeasurement.get(
                                                row.measurement,
                                            )!.color,
                                        }"
                                        aria-hidden="true"
                                    />
                                    <span>{{ row.label }}</span>
                                </div>
                            </td>
                            <td
                                class="whitespace-nowrap py-2.5 pr-3 text-right font-mono text-[12.5px]/5 tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                {{ formatUsageValue(row.current_value) }} {{ row.unit }}
                            </td>
                            <td
                                class="whitespace-nowrap py-2.5 text-right font-mono text-[12.5px]/5 tabular-nums"
                            >
                                <span class="font-medium text-neutral-950 dark:text-white">
                                    {{ formatUsd(row.estimated_usd) }}
                                </span>
                                <span
                                    v-if="driverByMeasurement.get(row.measurement)"
                                    class="ms-1.5 inline-block w-8 text-right text-[11.5px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ driverByMeasurement.get(row.measurement)!.shareLabel }}
                                </span>
                            </td>
                        </tr>

                        <tr v-if="showBilledColumns && core.overage_monthly_usd > 0">
                            <td
                                class="whitespace-nowrap py-2.5 pr-3 font-medium text-rose-700 dark:text-rose-400"
                            >
                                Credit overage
                            </td>
                            <td
                                class="whitespace-nowrap py-2.5 pr-3 text-right font-mono text-[12.5px]/5 tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                Above {{ formatUsd(includedCreditUsd) }}
                            </td>
                            <td
                                class="whitespace-nowrap py-2.5 text-right font-mono text-[12.5px]/5 font-medium tabular-nums text-rose-700 dark:text-rose-400"
                            >
                                +{{ formatUsd(core.overage_monthly_usd) }}
                            </td>
                        </tr>
                    </tbody>
                </AdminTable>

                <div v-if="includedCreditUsd > 0" class="mt-auto pt-5">
                    <div class="border-t border-neutral-100 pt-4 dark:border-neutral-900">
                        <div class="mb-2 flex items-baseline justify-between gap-2 text-[12.5px]/4">
                            <span class="text-neutral-600 dark:text-neutral-300">
                                Included credit
                            </span>
                            <span class="font-mono whitespace-nowrap tabular-nums">
                                <strong class="font-semibold text-neutral-950 dark:text-white">
                                    {{ formatUsd(core.metered_monthly_usd) }}
                                </strong>
                                <span class="text-neutral-500 dark:text-neutral-400">
                                    / {{ formatUsd(includedCreditUsd) }} ({{
                                        formatPercent(creditUsageRatio, 0)
                                    }})
                                </span>
                            </span>
                        </div>
                        <div
                            v-if="creditSegments.length > 0"
                            class="flex h-2 w-full gap-0.5 overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
                        >
                            <UTooltip
                                v-for="(seg, idx) in creditSegments"
                                :key="seg.id"
                                :text="seg.tooltip"
                            >
                                <div
                                    class="voicett-anim-seg h-full"
                                    :style="{
                                        width: `${seg.widthPct.toFixed(2)}%`,
                                        backgroundColor: seg.color,
                                        '--d': `${idx * 45}ms`,
                                    }"
                                />
                            </UTooltip>
                        </div>
                        <UProgress
                            v-else
                            :model-value="Math.min(100, Math.round(creditUsageRatio * 1000) / 10)"
                            :max="100"
                            color="neutral"
                            size="sm"
                        />
                    </div>
                </div>
            </template>
        </AdminCard>

        <!-- Right pane: Compute & memory / Metered run-rate line chart -->
        <LineChart
            :title="chart.title"
            :subtitle="chart.subtitle"
            :labels="chart.labels"
            :tooltip-labels="chart.tooltipLabels"
            :series="chart.series"
            :unit="chartMode === 'cost' ? '/mo' : 'vCPU'"
            :right-unit="chart.rightUnit"
            :left-axis-prefix="chart.leftAxisPrefix"
            :compact-ticks="true"
            :kpis="chart.kpis"
            :expected-kpis="3"
            :reference-lines="chart.referenceLines"
            :tooltip-footnotes="chart.tooltipFootnotes"
            :markers="chart.deployMarkers"
            marker-legend-label="Deploy"
            :aspect-width="760"
            :height="240"
            :loading="chart.pending"
            :flat="props.flush"
        >
            <template #controls>
                <InlineSwitch
                    :model-value="chartMode"
                    :options="CORE_CHART_MODE_OPTIONS"
                    label="Core chart view"
                    @update:model-value="emit('update:chartMode', $event)"
                />
            </template>
        </LineChart>
    </div>
</template>
