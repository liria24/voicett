<script setup lang="ts">
import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type {
    ChartKpiItem,
    ChartPointHighlight,
    ChartTooltipNote,
} from "~~/shared/types/dashboard";
import {
    formatBytes,
    formatCompactNumber,
    formatDateTime,
    formatPercent,
    formatUsd,
} from "~~/shared/utils/format";

import type { ChartSeries, ChartVerticalMarker } from "~/components/LineChart.vue";

const props = defineProps<{
    web: CloudflareCostSnapshot | null;
    timeZone: string;
    sectionMeta: string;
    pending: boolean;
    chartPending: boolean;
    chartSubtitle: string;
    chartLabels: string[];
    chartTooltipLabels: string[];
    chartSeries: ChartSeries[];
    chartKpis: readonly ChartKpiItem[];
    errorHighlights: readonly ChartPointHighlight[];
    extraLegendBadge: { label: string; dotColor: string; yAxis?: "left" | "right" } | null;
    chartTooltipFootnotes: readonly (readonly ChartTooltipNote[] | null)[];
    deployMarkers: ChartVerticalMarker[];
}>();

const visibleBreakdown = computed(() => props.web?.breakdown ?? []);

function formatTriggerLabel(raw: string | undefined): string {
    if (!raw) {
        return "Deployment";
    }
    switch (raw.toLowerCase()) {
        case "deployment":
            return "Deploy";
        case "secret":
            return "Secret update";
        case "rollback":
            return "Rollback";
        default:
            return raw.charAt(0).toUpperCase() + raw.slice(1);
    }
}
</script>

<template>
    <div class="mt-8 border-t border-neutral-200 pt-8 dark:border-neutral-800">
        <div class="mb-3 flex flex-wrap items-baseline justify-between gap-2">
            <h2
                class="text-[16px]/6 font-semibold tracking-[-0.02em] text-neutral-950 dark:text-white"
            >
                Web
            </h2>
            <span class="text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400">
                {{ sectionMeta }}
            </span>
        </div>

        <UAlert
            v-if="web?.configured && web.error"
            color="warning"
            variant="subtle"
            icon="i-ph-warning"
            title="Partial Web metrics data."
            :description="web.error"
            class="mb-6"
        />

        <div v-if="pending" class="grid grid-cols-1 gap-6 lg:grid-cols-3" aria-hidden="true">
            <USkeleton class="h-56 rounded-xl lg:col-span-2" />
            <USkeleton class="h-56 rounded-xl" />
        </div>

        <template v-else-if="web && !web.configured">
            <section
                class="rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="grid grid-cols-1 gap-6 md:grid-cols-2">
                    <div>
                        <h3
                            class="mb-4 text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                        >
                            Runtime profile
                        </h3>
                        <dl class="space-y-2 text-[13px]/5">
                            <div class="flex items-center justify-between gap-2">
                                <dt class="text-neutral-500 dark:text-neutral-400">Hosting</dt>
                                <dd class="font-medium text-neutral-950 dark:text-white">
                                    Edge worker ({{ web.script_name }})
                                </dd>
                            </div>
                            <div class="flex items-center justify-between gap-2">
                                <dt class="text-neutral-500 dark:text-neutral-400">Database</dt>
                                <dd class="text-neutral-950 dark:text-white">D1 SQLite</dd>
                            </div>
                            <div class="flex items-center justify-between gap-2">
                                <dt class="text-neutral-500 dark:text-neutral-400">Schedule</dt>
                                <dd class="tabular-nums text-neutral-950 dark:text-white">
                                    Every 1m (uptime &amp; cache)
                                </dd>
                            </div>
                        </dl>
                    </div>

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
            </section>
        </template>

        <template v-else-if="web">
            <div class="grid grid-cols-1 gap-6 lg:grid-cols-3">
                <section
                    class="rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 lg:col-span-2 dark:border-neutral-800 dark:bg-neutral-950"
                >
                    <h3 class="mb-4 text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                        Usage &amp; quota
                    </h3>

                    <AdminEmptyState
                        v-if="visibleBreakdown.length === 0"
                        figure="drawer"
                        description="No usage data for this billing month."
                        padding-class="py-8"
                    />

                    <AdminTable v-else>
                        <thead>
                            <tr>
                                <th class="pr-4">Resource</th>
                                <th class="pr-4 text-right">Usage (month)</th>
                                <th class="hidden pr-4 text-right sm:table-cell">Included</th>
                                <th class="text-right">Est. monthly</th>
                            </tr>
                        </thead>
                        <tbody>
                            <tr v-for="row in visibleBreakdown" :key="row.key">
                                <td
                                    class="whitespace-nowrap py-3 pr-4 font-medium text-neutral-950 dark:text-white"
                                >
                                    {{ row.label }}
                                </td>
                                <td
                                    class="whitespace-nowrap py-3 pr-4 text-right text-[13px]/5 tabular-nums text-neutral-600 dark:text-neutral-300"
                                >
                                    {{ row.display_usage }}
                                </td>
                                <td
                                    class="hidden whitespace-nowrap py-3 pr-4 text-right text-[13px]/5 tabular-nums text-neutral-500 sm:table-cell dark:text-neutral-400"
                                >
                                    {{ row.included_quota }}
                                </td>
                                <td
                                    class="whitespace-nowrap py-3 text-right font-medium tabular-nums text-neutral-950 dark:text-white"
                                >
                                    {{ formatUsd(row.estimated_usd) }}
                                </td>
                            </tr>
                        </tbody>
                    </AdminTable>
                </section>

                <section
                    class="flex flex-col justify-between rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
                >
                    <div>
                        <div class="mb-4 flex items-baseline justify-between gap-2">
                            <h3
                                class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                            >
                                Database (D1)
                            </h3>
                            <span
                                v-if="web.d1"
                                class="text-[13px]/5 font-medium tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                {{ formatPercent(web.d1.usage_ratio, 2) }}
                            </span>
                        </div>

                        <template v-if="web.d1">
                            <p class="flex items-baseline gap-1.5 tabular-nums">
                                <span
                                    class="text-trim text-[22px] font-semibold leading-none tracking-tight text-neutral-950 dark:text-white"
                                >
                                    {{ formatBytes(web.d1.database_size_bytes) }}
                                </span>
                                <span
                                    class="text-[14px]/5 font-normal text-neutral-500 dark:text-neutral-400"
                                >
                                    / 5 GB
                                </span>
                            </p>
                            <UProgress
                                :model-value="
                                    Math.min(100, Math.round(web.d1.usage_ratio * 1000) / 10)
                                "
                                :max="100"
                                color="neutral"
                                size="sm"
                                class="mt-3.5"
                                :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                            />
                            <p
                                class="mt-3 text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                {{ formatCompactNumber(web.d1.read_queries) }} reads ·
                                {{ formatCompactNumber(web.d1.write_queries) }} writes
                            </p>
                        </template>
                        <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                            Storage metrics unavailable
                        </p>
                    </div>

                    <div class="mt-5 border-t border-neutral-100 pt-5 dark:border-neutral-900">
                        <h3
                            class="mb-4 text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                        >
                            Deployment
                        </h3>

                        <dl v-if="web.latest_deployment" class="space-y-2 text-[13px]/5">
                            <div class="flex items-center justify-between gap-2">
                                <dt class="text-neutral-500 dark:text-neutral-400">Deployed</dt>
                                <dd
                                    class="whitespace-nowrap tabular-nums text-neutral-950 dark:text-white"
                                >
                                    {{ formatDateTime(web.latest_deployment.created_at, timeZone) }}
                                </dd>
                            </div>
                            <div class="flex items-center justify-between gap-2">
                                <dt class="text-neutral-500 dark:text-neutral-400">Trigger</dt>
                                <dd class="whitespace-nowrap text-neutral-950 dark:text-white">
                                    {{ formatTriggerLabel(web.latest_deployment.triggered_by) }}
                                </dd>
                            </div>
                            <div class="flex items-center justify-between gap-2">
                                <dt class="text-neutral-500 dark:text-neutral-400">Schedule</dt>
                                <dd
                                    class="whitespace-nowrap tabular-nums text-neutral-950 dark:text-white"
                                >
                                    1m uptime cron
                                </dd>
                            </div>
                        </dl>
                        <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                            Deployment history unavailable
                        </p>
                    </div>
                </section>
            </div>

            <div class="mt-6">
                <LineChart
                    title="Requests & CPU"
                    :subtitle="chartSubtitle"
                    :labels="chartLabels"
                    :tooltip-labels="chartTooltipLabels"
                    :series="chartSeries"
                    unit="reqs"
                    right-unit="ms"
                    left-axis-label="reqs"
                    right-axis-label="ms"
                    :compact-ticks="true"
                    :kpis="chartKpis"
                    :expected-kpis="4"
                    :point-highlights="errorHighlights"
                    :extra-legend-badge="extraLegendBadge"
                    :tooltip-footnotes="chartTooltipFootnotes"
                    :markers="deployMarkers"
                    marker-legend-label="Deploy"
                    :aspect-width="1040"
                    :height="240"
                    :loading="chartPending"
                />
            </div>
        </template>
    </div>
</template>
