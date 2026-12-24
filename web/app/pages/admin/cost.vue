<script setup lang="ts">
import { formatNumber, formatUsd } from "~~/shared/utils/format";

import { COST_RANGE_OPTIONS } from "~/composables/useCostData";

definePageMeta({
    layout: "admin",
    auth: "user",
});

useHead({
    title: "Cost - voicett",
});

const {
    selectedRange,
    errorMessage,
    loading,
    core,
    web,
    total30dStats,
    combinedMonthlyUsd,
    combinedMonthlyDetail,
    costPer1kRequests,
    costPerVcHour,
    corePlanLabel,
    coreSectionMeta,
    webSectionMeta,
    cycleRangeDetail,
    cycleForecastMeta,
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
} = await useCostData();
</script>

<template>
    <AdminPanel id="cost" title="Cost" :loading="loading" @refresh="refreshAll">
        <template #controls>
            <ResponsiveSegmentedControl
                :model-value="selectedRange"
                :options="COST_RANGE_OPTIONS"
                label="Time range"
                breakpoint="sm"
                icon="i-ph-clock"
                select-class="w-[104px] bg-white tabular-nums dark:bg-neutral-950"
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

        <AdminCostCoreCostSection
            :core="core"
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
            :section-meta="webSectionMeta"
            :pending="webPending"
            :chart-pending="webChartPending"
            :chart-labels="webChartLabels"
            :chart-series="webChartSeries"
            :deploy-markers="webDeployMarkers"
        />
    </AdminPanel>
</template>
