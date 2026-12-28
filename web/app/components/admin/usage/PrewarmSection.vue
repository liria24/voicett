<script setup lang="ts">
import type { AdminOverviewResponse, TimeRange } from "~~/shared/types/voicett";
import { formatNumber, formatPercent } from "~~/shared/utils/format";
import { buildPrewarmSummary } from "~~/shared/utils/prewarm-summary";

const props = defineProps<{
    overview: AdminOverviewResponse | null;
    range: TimeRange;
    pending: boolean;
}>();

const summary = computed(() => buildPrewarmSummary(props.overview?.telemetry, props.range));

const metaLabel = computed(() => {
    if (!summary.value) {
        return props.range === "24h" ? "24h" : "7d";
    }
    return summary.value.windowLabel;
});

const kpiTiles = computed(() => {
    const s = summary.value;
    if (!s) {
        return [];
    }
    return [
        { label: "Hit rate", value: s.attempts > 0 ? formatPercent(s.hitRate) : "-" },
        { label: "Attempts", value: formatNumber(s.attempts) },
        { label: "Hits", value: formatNumber(s.hits) },
        { label: "Guard skips", value: formatNumber(s.skippedGuard) },
        {
            label: "Cooldown skips",
            value: formatNumber(s.skippedCooldown),
            spanClass: "col-span-2 sm:col-span-4 lg:col-span-1",
        },
    ];
});
</script>

<template>
    <AdminCard
        v-if="overview || pending"
        title="Predictive prewarm"
        micro-subtitle="Voice residency"
        :meta="metaLabel"
        class="mt-6"
    >
        <div v-if="pending && !overview" class="space-y-3 py-1" aria-hidden="true">
            <div class="grid grid-cols-2 gap-3 sm:grid-cols-4">
                <USkeleton v-for="n in 4" :key="n" class="h-12 rounded-lg" />
            </div>
            <USkeleton class="h-24 w-full rounded-lg" />
        </div>

        <AdminEmptyState
            v-else-if="!summary || summary.totalEvents === 0"
            description="No predictive prewarm events recorded in this window."
            padding-class="py-6"
        />

        <div v-else class="space-y-5">
            <div class="grid grid-cols-2 gap-3 sm:grid-cols-4 lg:grid-cols-5">
                <div
                    v-for="tile in kpiTiles"
                    :key="tile.label"
                    class="rounded-lg border border-neutral-200 px-3 py-2.5 dark:border-neutral-800"
                    :class="tile.spanClass"
                >
                    <p class="text-micro text-neutral-500 dark:text-neutral-400">
                        {{ tile.label }}
                    </p>
                    <p
                        class="mt-1.5 text-[18px]/6 font-semibold tabular-nums text-neutral-950 dark:text-white"
                    >
                        {{ tile.value }}
                    </p>
                </div>
            </div>

            <p
                v-if="summary.errors > 0"
                class="text-[12px]/4 tabular-nums text-rose-700 dark:text-rose-400"
            >
                {{ formatNumber(summary.errors) }} prewarm error{{
                    summary.errors === 1 ? "" : "s"
                }}
                observed in this window.
            </p>

            <AdminTable v-if="summary.rows.length > 0">
                <thead>
                    <tr>
                        <th class="pr-4">Trigger</th>
                        <th class="pr-4 text-right">Attempts</th>
                        <th class="pr-4 text-right">Hits</th>
                        <th class="pr-4 text-right">Hit rate</th>
                        <th class="hidden pr-4 text-right sm:table-cell">Guard skips</th>
                        <th class="hidden pr-4 text-right md:table-cell">Cooldown skips</th>
                        <th class="text-right">Errors</th>
                    </tr>
                </thead>
                <tbody>
                    <tr v-for="row in summary.rows" :key="row.source">
                        <td class="py-3 pr-4">
                            <div class="min-w-0">
                                <p class="font-medium text-neutral-950 dark:text-white">
                                    {{ row.label }}
                                </p>
                                <p class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                                    {{ row.description }}
                                </p>
                            </div>
                        </td>
                        <td class="whitespace-nowrap py-3 pr-4 text-right tabular-nums">
                            {{ formatNumber(row.attempts) }}
                        </td>
                        <td class="whitespace-nowrap py-3 pr-4 text-right tabular-nums">
                            {{ formatNumber(row.hits) }}
                        </td>
                        <td
                            class="whitespace-nowrap py-3 pr-4 text-right font-medium tabular-nums text-neutral-950 dark:text-white"
                        >
                            {{ row.attempts > 0 ? formatPercent(row.hitRate) : "-" }}
                        </td>
                        <td
                            class="hidden whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 sm:table-cell dark:text-neutral-300"
                        >
                            {{ formatNumber(row.skippedGuard) }}
                        </td>
                        <td
                            class="hidden whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 md:table-cell dark:text-neutral-300"
                        >
                            {{ formatNumber(row.skippedCooldown) }}
                        </td>
                        <td
                            class="whitespace-nowrap py-3 text-right tabular-nums"
                            :class="
                                row.errors > 0
                                    ? 'font-medium text-rose-700 dark:text-rose-400'
                                    : 'text-neutral-500 dark:text-neutral-400'
                            "
                        >
                            {{ formatNumber(row.errors) }}
                        </td>
                    </tr>
                </tbody>
            </AdminTable>
        </div>
    </AdminCard>
</template>
