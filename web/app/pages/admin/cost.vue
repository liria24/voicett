<script setup lang="ts">
import { formatUsd } from "~~/shared/utils/format";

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
    timeZone,
    errorMessage,
    loading,
    lastUpdated,
    core,
    web,
    combinedMonthlyUsd,
    monthlyBillStatusDot,
    combinedMonthlyMeta,
    combinedMonthlyDetail,
    coreUsageCardValue,
    coreUsageCardMeta,
    coreUsageStatusDot,
    coreUsageCardDetail,
    burnPaceSummary,
    quotaPeakSummary,
    coreSectionMeta,
    webSectionMeta,
    coreDeploymentHealthy,
    coreRecentDeploys30d,
    coreCostDrivers,
    coreChartTitle,
    coreChartSubtitle,
    coreChartLabels,
    coreChartTooltipLabels,
    coreChartSeries,
    coreChartRightUnit,
    coreChartLeftAxisPrefix,
    coreChartKpis,
    coreChartReferenceLines,
    coreChartTooltipFootnotes,
    coreDeployMarkers,
    webRecentDeploys30d,
    webChartSubtitle,
    webChartLabels,
    webChartTooltipLabels,
    webChartSeries,
    webChartKpis,
    webErrorHighlights,
    webExtraLegendBadge,
    webChartTooltipFootnotes,
    webDeployMarkers,
    corePending,
    coreChartPending,
    webPending,
    webChartPending,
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
                :value="combinedMonthlyUsd !== null ? formatUsd(combinedMonthlyUsd) : '-'"
                :status-dot="monthlyBillStatusDot"
                :meta="combinedMonthlyMeta"
                :detail="combinedMonthlyDetail"
            />
            <StatCard
                label="Core usage"
                :value="coreUsageCardValue"
                :status-dot="coreUsageStatusDot"
                :meta="coreUsageCardMeta"
                :detail="coreUsageCardDetail"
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

        <AdminCostCoreCostSection
            v-model:chart-mode="coreChartMode"
            :core="core"
            :time-zone="timeZone"
            :section-meta="coreSectionMeta"
            :deployment-healthy="coreDeploymentHealthy"
            :recent-deploys-30d="coreRecentDeploys30d"
            :pending="corePending"
            :chart-pending="coreChartPending"
            :cost-drivers="coreCostDrivers"
            :chart-title="coreChartTitle"
            :chart-subtitle="coreChartSubtitle"
            :chart-labels="coreChartLabels"
            :chart-tooltip-labels="coreChartTooltipLabels"
            :chart-series="coreChartSeries"
            :chart-right-unit="coreChartRightUnit"
            :chart-left-axis-prefix="coreChartLeftAxisPrefix"
            :chart-kpis="coreChartKpis"
            :chart-reference-lines="coreChartReferenceLines"
            :chart-tooltip-footnotes="coreChartTooltipFootnotes"
            :deploy-markers="coreDeployMarkers"
        />

        <AdminCostWebCostSection
            :web="web"
            :time-zone="timeZone"
            :section-meta="webSectionMeta"
            :recent-deploys-30d="webRecentDeploys30d"
            :pending="webPending"
            :chart-pending="webChartPending"
            :chart-subtitle="webChartSubtitle"
            :chart-labels="webChartLabels"
            :chart-tooltip-labels="webChartTooltipLabels"
            :chart-series="webChartSeries"
            :chart-kpis="webChartKpis"
            :error-highlights="webErrorHighlights"
            :extra-legend-badge="webExtraLegendBadge"
            :chart-tooltip-footnotes="webChartTooltipFootnotes"
            :deploy-markers="webDeployMarkers"
        />
    </AdminPanel>
</template>
