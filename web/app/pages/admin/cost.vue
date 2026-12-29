<script setup lang="ts">
import { COST_RANGE_OPTIONS } from "~/composables/useCostData";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Cost - voicett",
});

const {
    selectedRange,
    coreChartMode,
    errorMessage,
    loading,
    lastUpdated,
    core,
    web,
    monthlyBill,
    coreUsageCard,
    burnPaceSummary,
    quotaPeakSummary,
    dailyCostChart,
    coreSectionMeta,
    webSectionMeta,
    coreCostDrivers,
    coreChart,
    webChart,
    corePending,
    webPending,
    handleRangeHover,
    selectRange,
    refreshAll,
} = useCostData();
</script>

<template>
    <AdminPanel
        id="cost"
        title="Cost"
        :loading="loading"
        :last-updated="lastUpdated"
        @refresh="refreshAll"
    >
        <template #controls>
            <ResponsiveSegmentedControl
                :model-value="selectedRange"
                :options="COST_RANGE_OPTIONS"
                label="Time range"
                breakpoint="sm"
                icon="i-ph-clock"
                select-class="w-26 tabular-nums"
                @update:model-value="selectRange($event)"
                @hover="handleRangeHover($event)"
            />
        </template>

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            icon="i-ph-warning-circle"
            :description="errorMessage"
            class="mb-6"
        />

        <UAlert
            v-else-if="core && !core.configured"
            color="neutral"
            variant="outline"
            icon="i-ph-info"
            title="Core billing not configured."
            description="Set RAILWAY_API_TOKEN and RAILWAY_PROJECT_ID to load Core billing and resource metrics."
            class="mb-6 bg-neutral-50 dark:bg-neutral-900/70"
        />

        <UAlert
            v-else-if="core?.error"
            color="warning"
            variant="subtle"
            icon="i-ph-warning"
            title="Partial Core cost data."
            :description="core.error"
            class="mb-6"
        />

        <StatGrid :cols="4">
            <StatCard
                label="Monthly bill"
                :value="monthlyBill.value"
                :status-dot="monthlyBill.statusDot"
                :meta="monthlyBill.meta"
                :detail="monthlyBill.detail"
            />
            <StatCard
                label="Core usage"
                :value="coreUsageCard.value"
                :status-dot="coreUsageCard.statusDot"
                :meta="coreUsageCard.meta"
                :detail="coreUsageCard.detail"
            />
            <StatCard
                label="Daily burn"
                :value="burnPaceSummary ? burnPaceSummary.valueText : '-'"
                :status-dot="burnPaceSummary?.statusDot"
                :meta="burnPaceSummary?.meta"
                :detail="burnPaceSummary ? burnPaceSummary.detail : 'Core metered pace'"
            />
            <StatCard
                label="Quota peak"
                :value="quotaPeakSummary ? quotaPeakSummary.valueText : '-'"
                :status-dot="quotaPeakSummary?.statusDot"
                :meta="quotaPeakSummary?.meta"
                :detail="quotaPeakSummary ? quotaPeakSummary.detail : 'Credit & included quotas'"
            />
        </StatGrid>

        <div v-if="corePending || !core || core.configured" class="mt-6">
            <StackedBarChart
                title="Daily cost"
                :subtitle="dailyCostChart.subtitle"
                :labels="dailyCostChart.labels"
                :tooltip-labels="dailyCostChart.tooltipLabels"
                :series="dailyCostChart.series"
                value-prefix="$"
                empty-value-label="No metered spend recorded"
                :kpis="dailyCostChart.kpis"
                :expected-kpis="3"
                :show-percent-in-tooltip="true"
                :show-legend-share="true"
                :tooltip-footnotes="dailyCostChart.tooltipFootnotes"
                :aspect-width="1040"
                :height="210"
                :loading="dailyCostChart.pending"
            >
                <template v-if="dailyCostChart.creditPaceLabel" #controls>
                    <span class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400">
                        {{ dailyCostChart.creditPaceLabel }}
                    </span>
                </template>
            </StackedBarChart>
        </div>

        <AdminCostCoreCostSection
            v-model:chart-mode="coreChartMode"
            :core="core"
            :section-meta="coreSectionMeta"
            :pending="corePending"
            :cost-drivers="coreCostDrivers"
            :chart="coreChart"
        />

        <AdminCostWebCostSection
            :web="web"
            :section-meta="webSectionMeta"
            :pending="webPending"
            :chart="webChart"
        />
    </AdminPanel>
</template>
