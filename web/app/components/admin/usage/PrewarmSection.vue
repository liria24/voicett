<script setup lang="ts">
import type { AdminOverviewResponse, TimeRange } from "~~/shared/types/voicett";
import { formatNumber, formatPercent } from "~~/shared/utils/format";
import { buildPrewarmSummary } from "~~/shared/utils/prewarm-summary";

const props = withDefaults(
    defineProps<{
        overview: AdminOverviewResponse | null;
        range: TimeRange;
        pending: boolean;
        flat?: boolean;
    }>(),
    {
        flat: false,
    },
);

const summary = computed(() => buildPrewarmSummary(props.overview?.telemetry, props.range));

const metaLabel = computed(() => {
    if (!summary.value) {
        return props.range === "24h" ? "24h" : "7d";
    }
    if (props.flat && summary.value.attempts > 0) {
        return `${formatPercent(summary.value.hitRate)} hit · ${summary.value.windowLabel}`;
    }
    return summary.value.windowLabel;
});

const kpiTiles = computed(() => {
    const s = summary.value;
    if (!s) {
        return [];
    }
    if (props.flat) {
        return [
            { label: "Attempts", value: formatNumber(s.attempts), spanClass: undefined },
            { label: "Hits", value: formatNumber(s.hits), spanClass: undefined },
            {
                label: "Skips",
                value: formatNumber(s.skippedGuard + s.skippedCooldown),
                spanClass: undefined,
            },
        ];
    }
    return [
        {
            label: "Hit rate",
            value: s.attempts > 0 ? formatPercent(s.hitRate) : "-",
            spanClass: undefined,
        },
        { label: "Attempts", value: formatNumber(s.attempts), spanClass: undefined },
        { label: "Hits", value: formatNumber(s.hits), spanClass: undefined },
        { label: "Guard skips", value: formatNumber(s.skippedGuard), spanClass: undefined },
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
        :title="props.flat ? 'Prewarm' : 'Predictive prewarm'"
        :micro-subtitle="props.flat ? undefined : 'Voice residency'"
        :meta="metaLabel"
        :flat="props.flat"
        :class="props.flat ? 'h-full' : 'mt-6'"
    >
        <div v-if="pending && !overview" class="space-y-3 py-1" aria-hidden="true">
            <div class="grid grid-cols-3 gap-3">
                <USkeleton v-for="n in 3" :key="n" class="h-12 rounded-lg" />
            </div>
            <USkeleton class="h-24 w-full rounded-lg" />
        </div>

        <AdminEmptyState
            v-else-if="!summary || summary.totalEvents === 0"
            description="No predictive prewarm events recorded in this window."
            padding-class="py-6"
        />

        <div v-else class="space-y-4">
            <div
                v-if="props.flat"
                class="grid grid-cols-3 gap-4 border-b border-neutral-100 pb-4 dark:border-neutral-900"
            >
                <div v-for="tile in kpiTiles" :key="tile.label">
                    <p class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                        {{ tile.label }}
                    </p>
                    <p
                        class="mt-1 font-mono text-[18px]/6 font-semibold tabular-nums text-neutral-950 dark:text-white"
                    >
                        {{ tile.value }}
                    </p>
                </div>
            </div>

            <div v-else class="grid grid-cols-2 gap-3 sm:grid-cols-4 lg:grid-cols-5">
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
                        class="mt-1.5 font-mono text-[18px]/6 font-semibold tabular-nums text-neutral-950 dark:text-white"
                    >
                        {{ tile.value }}
                    </p>
                </div>
            </div>

            <p
                v-if="summary.errors > 0"
                class="font-mono text-[12px]/4 tabular-nums text-rose-700 dark:text-rose-400"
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
                        <th v-if="!props.flat" class="hidden pr-4 text-right sm:table-cell">
                            Guard skips
                        </th>
                        <th v-if="!props.flat" class="hidden pr-4 text-right md:table-cell">
                            Cooldown skips
                        </th>
                        <th class="text-right">Errors</th>
                    </tr>
                </thead>
                <tbody>
                    <tr v-for="row in summary.rows" :key="row.source">
                        <td class="py-2.5 pr-4">
                            <div class="min-w-0">
                                <p class="font-medium text-neutral-950 dark:text-white">
                                    {{ row.label }}
                                </p>
                                <p
                                    v-if="!props.flat"
                                    class="text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ row.description }}
                                </p>
                            </div>
                        </td>
                        <td
                            class="whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[13px]/5 tabular-nums"
                        >
                            {{ formatNumber(row.attempts) }}
                        </td>
                        <td
                            class="whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[13px]/5 tabular-nums"
                        >
                            {{ formatNumber(row.hits) }}
                        </td>
                        <td
                            class="whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[13px]/5 font-medium tabular-nums text-neutral-950 dark:text-white"
                        >
                            {{ row.attempts > 0 ? formatPercent(row.hitRate) : "-" }}
                        </td>
                        <td
                            v-if="!props.flat"
                            class="hidden whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[13px]/5 tabular-nums text-neutral-600 sm:table-cell dark:text-neutral-300"
                        >
                            {{ formatNumber(row.skippedGuard) }}
                        </td>
                        <td
                            v-if="!props.flat"
                            class="hidden whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[13px]/5 tabular-nums text-neutral-600 md:table-cell dark:text-neutral-300"
                        >
                            {{ formatNumber(row.skippedCooldown) }}
                        </td>
                        <td
                            class="whitespace-nowrap py-2.5 text-right font-mono text-[13px]/5 tabular-nums"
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
