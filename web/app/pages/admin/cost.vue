<script setup lang="ts">
import { formatNumber, formatUsd } from "~~/shared/utils/format";

import { COST_BILLING_MODE_OPTIONS, COST_RANGE_OPTIONS } from "~/composables/useCostData";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Cost - voicett",
});

const {
    selectedRange,
    billingMode,
    setBillingMode,
    timeZone,
    timeZoneLabel,
    errorMessage,
    loading,
    lastUpdated,
    core,
    web,
    total30dStats,
    billingBasisDescription,
    combinedMonthlyUsd,
    combinedMonthlyLabel,
    combinedMonthlyMeta,
    combinedMonthlyDetail,
    coreUsageCardLabel,
    coreUsageCardValue,
    coreUsageCardMeta,
    coreUsageCardDetail,
    unitCostBasisLabel,
    costPer1kRequests,
    costPerVcHour,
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
} = await useCostData();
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

        <!-- Two-axis billing mode selector (Billed incl. base plans vs Usage only) -->
        <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
            <p class="text-[13px] text-neutral-500 dark:text-neutral-400">
                {{ billingBasisDescription }}
            </p>
            <SegmentedControl
                :model-value="billingMode"
                :options="COST_BILLING_MODE_OPTIONS"
                label="Billing calculation basis"
                @update:model-value="setBillingMode($event)"
            />
        </div>

        <StatGrid :cols="4">
            <StatCard
                :label="combinedMonthlyLabel"
                :value="combinedMonthlyUsd !== null ? formatUsd(combinedMonthlyUsd) : '-'"
                :meta="combinedMonthlyMeta"
                :detail="combinedMonthlyDetail"
            />
            <StatCard
                :label="coreUsageCardLabel"
                :value="coreUsageCardValue"
                :meta="coreUsageCardMeta"
                :detail="coreUsageCardDetail"
            />
            <StatCard
                label="Per 1k requests"
                :value="costPer1kRequests !== null ? formatUsd(costPer1kRequests) : '-'"
                :meta="unitCostBasisLabel"
                :detail="`${formatNumber(total30dStats.requests)} reqs (30d)`"
            />
            <StatCard
                label="Per VC hour"
                :value="costPerVcHour !== null ? formatUsd(costPerVcHour) : '-'"
                :meta="unitCostBasisLabel"
                :detail="`${total30dStats.vcHours.toFixed(1)} hrs (30d)`"
            />
        </StatGrid>

        <AdminCostCoreCostSection
            :core="core"
            :billing-mode="billingMode"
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
            :billing-mode="billingMode"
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
