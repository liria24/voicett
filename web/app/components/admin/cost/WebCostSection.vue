<script setup lang="ts">
import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import { formatUsd } from "~~/shared/utils/format";

import type { WebCostChartModel } from "~/utils/cost-view-models";

const props = withDefaults(
    defineProps<{
        web: CloudflareCostSnapshot | null;
        sectionMeta: string;
        pending: boolean;
        chart: WebCostChartModel;
        flush?: boolean;
    }>(),
    {
        flush: false,
    },
);

const visibleBreakdown = computed(() => props.web?.breakdown ?? []);

function quotaFillPct(ratio: number | undefined): number {
    if (typeof ratio !== "number" || !Number.isFinite(ratio) || ratio <= 0) {
        return 0;
    }
    return Math.min(100, Math.max(1, Math.round(ratio * 100)));
}

function quotaToneClass(ratio: number | undefined): string {
    if (typeof ratio !== "number" || !Number.isFinite(ratio)) {
        return "bg-emerald-500/85";
    }
    if (ratio >= 1) {
        return "bg-rose-500";
    }
    if (ratio >= 0.85) {
        return "bg-amber-500";
    }
    return "bg-emerald-500/85";
}
</script>

<template>
    <div>
        <div
            v-if="web?.configured && web.error"
            class="border-b border-neutral-200 px-5 py-3 sm:px-6 dark:border-neutral-800"
        >
            <UAlert
                color="warning"
                variant="subtle"
                icon="i-ph-warning"
                title="Partial Web metrics data."
                :description="web.error"
            />
        </div>

        <div
            v-if="pending"
            class="grid grid-cols-1 divide-y divide-neutral-200 xl:grid-cols-[minmax(360px,460px)_minmax(0,1fr)] xl:divide-x xl:divide-y-0 dark:divide-neutral-800"
            aria-hidden="true"
        >
            <div class="p-5 sm:p-6">
                <USkeleton class="h-52 w-full rounded-lg" />
            </div>
            <div class="p-5 sm:p-6">
                <USkeleton class="h-56 w-full rounded-lg" />
            </div>
        </div>

        <template v-else-if="web && !web.configured">
            <AdminCard title="Web runtime" :meta="sectionMeta" :flat="props.flush">
                <div class="grid grid-cols-1 gap-6 md:grid-cols-2">
                    <dl class="space-y-2.5 text-[13px]/5">
                        <div class="flex items-center justify-between gap-2">
                            <dt class="text-neutral-500 dark:text-neutral-400">Hosting</dt>
                            <dd class="font-mono font-medium text-neutral-950 dark:text-white">
                                Edge worker ({{ web.script_name }})
                            </dd>
                        </div>
                        <div class="flex items-center justify-between gap-2">
                            <dt class="text-neutral-500 dark:text-neutral-400">Database</dt>
                            <dd class="font-mono text-neutral-950 dark:text-white">D1 SQLite</dd>
                        </div>
                        <div class="flex items-center justify-between gap-2">
                            <dt class="text-neutral-500 dark:text-neutral-400">Schedule</dt>
                            <dd class="font-mono tabular-nums text-neutral-950 dark:text-white">
                                Every 1m (uptime &amp; cache)
                            </dd>
                        </div>
                    </dl>

                    <div
                        class="flex flex-col justify-center border-t border-neutral-100 pt-5 md:border-l md:border-t-0 md:pl-6 md:pt-0 dark:border-neutral-900"
                    >
                        <p class="text-[14px]/5 font-medium text-neutral-950 dark:text-white">
                            Usage metrics not connected
                        </p>
                        <p
                            class="mt-1 text-[13px]/5 text-pretty text-neutral-500 dark:text-neutral-400"
                        >
                            Configure CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID to display Web
                            request volume, CPU latency, D1 usage, estimated cost, and deployment
                            history.
                        </p>
                    </div>
                </div>
            </AdminCard>
        </template>

        <div
            v-else-if="web"
            class="grid grid-cols-1 divide-y divide-neutral-200 xl:grid-cols-[minmax(360px,460px)_minmax(0,1fr)] xl:divide-x xl:divide-y-0 dark:divide-neutral-800"
        >
            <AdminCard
                title="Included quotas"
                :meta="web.plan === 'paid' ? 'Paid plan' : 'Free tier'"
                :flat="props.flush"
            >
                <AdminEmptyState
                    v-if="visibleBreakdown.length === 0"
                    figure="drawer"
                    description="No usage data for this billing month."
                    padding-class="py-8"
                />

                <div v-else class="space-y-4">
                    <div v-for="(row, idx) in visibleBreakdown" :key="row.key">
                        <div class="mb-1.5 flex items-baseline justify-between gap-2 text-[13px]/5">
                            <span class="truncate font-medium text-neutral-950 dark:text-white">
                                {{ row.label }}
                            </span>
                            <span
                                class="shrink-0 font-mono text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                <strong class="font-medium text-neutral-950 dark:text-white">
                                    {{ row.display_usage }}
                                </strong>
                                <template v-if="row.included_quota">
                                    / {{ row.included_quota }}
                                </template>
                                <template v-if="row.estimated_usd > 0">
                                    · {{ formatUsd(row.estimated_usd) }}
                                </template>
                            </span>
                        </div>
                        <div
                            class="h-1.5 w-full overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
                        >
                            <div
                                class="voicett-anim-seg h-full rounded-full"
                                :class="quotaToneClass(row.usage_ratio)"
                                :style="{
                                    width: `${quotaFillPct(row.usage_ratio)}%`,
                                    '--d': `${idx * 45}ms`,
                                }"
                            />
                        </div>
                    </div>
                </div>
            </AdminCard>

            <LineChart
                title="Requests & CPU"
                :subtitle="chart.subtitle"
                :labels="chart.labels"
                :tooltip-labels="chart.tooltipLabels"
                :series="chart.series"
                unit="reqs"
                right-unit="ms"
                :compact-ticks="true"
                :kpis="chart.kpis"
                :expected-kpis="3"
                :point-highlights="chart.errorHighlights"
                :extra-legend-badge="chart.extraLegendBadge"
                :tooltip-footnotes="chart.tooltipFootnotes"
                :markers="chart.deployMarkers"
                marker-legend-label="Deploy"
                :aspect-width="760"
                :height="240"
                :loading="chart.pending"
                :flat="props.flush"
            />
        </div>
    </div>
</template>
