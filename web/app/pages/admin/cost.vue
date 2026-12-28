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
    timeZone,
    errorMessage,
    loading,
    lastUpdated,
    core,
    web,
    monthlyBill,
    coreUsageCard,
    burnPaceSummary,
    quotaPeakSummary,
    coreSectionMeta,
    webSectionMeta,
    coreDeploymentHealthy,
    coreRecentDeploys30d,
    coreCostDrivers,
    coreChart,
    webRecentDeploys30d,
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

        <AdminCostCoreCostSection
            v-model:chart-mode="coreChartMode"
            :core="core"
            :time-zone="timeZone"
            :section-meta="coreSectionMeta"
            :deployment-healthy="coreDeploymentHealthy"
            :recent-deploys-30d="coreRecentDeploys30d"
            :pending="corePending"
            :cost-drivers="coreCostDrivers"
            :chart="coreChart"
        />

        <AdminCostWebCostSection
            :web="web"
            :time-zone="timeZone"
            :section-meta="webSectionMeta"
            :recent-deploys-30d="webRecentDeploys30d"
            :pending="webPending"
            :chart="webChart"
        />
    </AdminPanel>
</template>
