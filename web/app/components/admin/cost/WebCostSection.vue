<script setup lang="ts">
import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import { formatUsd } from "~~/shared/utils/format";

import type { WebCostChartModel } from "~/utils/cost-view-models";

const props = defineProps<{
    web: CloudflareCostSnapshot | null;
    sectionMeta: string;
    pending: boolean;
    chart: WebCostChartModel;
}>();

const visibleBreakdown = computed(() => props.web?.breakdown ?? []);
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

        <div v-if="pending" aria-hidden="true">
            <USkeleton class="h-56 w-full rounded-xl" />
            <USkeleton class="mt-6 h-64 w-full rounded-xl" />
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
            <section
                class="rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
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
                            <th class="pr-3 sm:pr-4">Resource</th>
                            <th class="pr-3 text-right sm:pr-4">Usage (month)</th>
                            <th class="hidden pr-4 text-right sm:table-cell">Included</th>
                            <th class="text-right">Est. monthly</th>
                        </tr>
                    </thead>
                    <tbody>
                        <tr v-for="row in visibleBreakdown" :key="row.key">
                            <td
                                class="whitespace-nowrap py-3 pr-3 font-medium text-neutral-950 sm:pr-4 dark:text-white"
                            >
                                {{ row.label }}
                            </td>
                            <td
                                class="whitespace-nowrap py-3 pr-3 text-right text-[13px]/5 tabular-nums text-neutral-600 sm:pr-4 dark:text-neutral-300"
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

            <div class="mt-6">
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
                    :aspect-width="1040"
                    :height="240"
                    :loading="chart.pending"
                />
            </div>
        </template>
    </div>
</template>
