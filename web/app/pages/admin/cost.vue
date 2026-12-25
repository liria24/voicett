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
    timeZone,
    timeZoneLabel,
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
                select-class="w-26 bg-white tabular-nums dark:bg-neutral-950"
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
            :core="core"
            :time-zone="timeZone"
            :time-zone-label="timeZoneLabel"
            :section-meta="coreSectionMeta"
            :deployment-healthy="coreDeploymentHealthy"
            :pending="corePending"
            :chart-pending="coreChartPending"
            :chart-labels="coreChartLabels"
            :chart-series="coreChartSeries"
            :deploy-markers="coreDeployMarkers"
        />

        <AdminCostWebCostSection
            :web="web"
            :time-zone="timeZone"
            :time-zone-label="timeZoneLabel"
            :section-meta="webSectionMeta"
            :pending="webPending"
            :chart-pending="webChartPending"
            :chart-labels="webChartLabels"
            :chart-series="webChartSeries"
            :deploy-markers="webDeployMarkers"
        />
    </AdminPanel>
</template>
