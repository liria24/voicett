<script setup lang="ts">
import type { AdminTabItem } from "~~/shared/types/dashboard";
import { formatUsd } from "~~/shared/utils/format";

import { COST_RANGE_OPTIONS } from "~/composables/useCostData";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Cost - voicett",
});

type CostProviderTab = "core" | "web";

const route = useRoute();
const router = useRouter();
const initialTab = route.query.tab === "web" ? "web" : "core";
const activeProviderTab = ref<CostProviderTab>(initialTab);

watch(
    () => route.query.tab,
    (tab) => {
        if (tab === "core" || tab === "web") {
            activeProviderTab.value = tab;
        }
    },
);

watch(activeProviderTab, (tab) => {
    const current = route.query.tab === "web" ? "web" : "core";
    if (tab === current) {
        return;
    }
    const nextQuery = { ...route.query };
    if (tab === "core") {
        delete nextQuery.tab;
    } else {
        nextQuery.tab = tab;
    }
    void router.replace({ query: nextQuery });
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

const includedCreditUsd = computed(() => {
    const raw = core.value?.billing?.included_credit_usd;
    return typeof raw === "number" && raw > 0 ? raw : 0;
});

const creditSegments = computed(() => {
    const rw = core.value;
    const credit = includedCreditUsd.value;
    if (!rw?.available || credit <= 0 || coreCostDrivers.value.drivers.length === 0) {
        return [];
    }
    const scaleRatio = Math.min(1, Math.max(0, rw.metered_monthly_usd / credit));
    return coreCostDrivers.value.drivers
        .filter((d) => d.estimatedUsd > 0)
        .map((d) => ({
            id: d.measurement,
            label: d.label,
            color: d.color,
            widthPct: Math.max(0.5, d.shareRatio * scaleRatio * 100),
            tooltip: `${d.label}: ${formatUsd(d.estimatedUsd)} (${d.shareLabel} of metered)`,
        }));
});

const providerTabs = computed<readonly AdminTabItem<CostProviderTab>[]>(() => [
    {
        id: "core",
        label: "Core · Railway",
        count: core.value?.available ? formatUsd(core.value.estimated_monthly_usd) : undefined,
    },
    {
        id: "web",
        label: "Web · Cloudflare",
        count:
            web.value?.configured && web.value.available
                ? formatUsd(web.value.estimated_monthly_usd)
                : undefined,
    },
]);
</script>

<template>
    <AdminPanel
        id="cost"
        title="Cost"
        :flush="true"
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

        <div
            v-if="errorMessage || (core && !core.configured) || core?.error"
            class="border-b border-neutral-200 px-5 py-3 sm:px-6 dark:border-neutral-800"
        >
            <UAlert
                v-if="errorMessage"
                color="error"
                variant="subtle"
                icon="i-ph-warning-circle"
                :description="errorMessage"
            />
            <UAlert
                v-else-if="core && !core.configured"
                color="neutral"
                variant="outline"
                icon="i-ph-info"
                title="Core billing not configured."
                description="Set RAILWAY_API_TOKEN and RAILWAY_PROJECT_ID to load Core billing and resource metrics."
                class="bg-neutral-50 dark:bg-neutral-900/70"
            />
            <UAlert
                v-else-if="core?.error"
                color="warning"
                variant="subtle"
                icon="i-ph-warning"
                title="Partial Core cost data."
                :description="core.error"
            />
        </div>

        <StatGrid :cols="4" :flush="true">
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
                :detail="creditSegments.length === 0 ? coreUsageCard.detail : undefined"
            >
                <template v-if="creditSegments.length > 0" #footer>
                    <div
                        class="flex h-1.5 w-full gap-0.5 overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800"
                        role="img"
                        :aria-label="coreUsageCard.detail"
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
                </template>
            </StatCard>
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

        <div
            v-if="corePending || !core || core.configured"
            class="border-b border-neutral-200 dark:border-neutral-800"
        >
            <StackedBarChart
                title="Daily spend"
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
                :height="200"
                :loading="dailyCostChart.pending"
                :flat="true"
            >
                <template v-if="dailyCostChart.creditPaceLabel" #controls>
                    <span
                        class="font-mono text-[12px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ dailyCostChart.creditPaceLabel }}
                    </span>
                </template>
            </StackedBarChart>
        </div>

        <AdminTabbedCard
            v-model="activeProviderTab"
            :tabs="providerTabs"
            label="Cost providers"
            id-prefix="cost-provider"
            :flush="true"
            body-class="p-0"
            min-height-class="min-h-0"
        >
            <AdminCostCoreCostSection
                v-if="activeProviderTab === 'core'"
                v-model:chart-mode="coreChartMode"
                :core="core"
                :section-meta="coreSectionMeta"
                :pending="corePending"
                :cost-drivers="coreCostDrivers"
                :chart="coreChart"
                :flush="true"
            />
            <AdminCostWebCostSection
                v-else
                :web="web"
                :section-meta="webSectionMeta"
                :pending="webPending"
                :chart="webChart"
                :flush="true"
            />
        </AdminTabbedCard>
    </AdminPanel>
</template>
