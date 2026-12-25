<script setup lang="ts">
import { Collapsible, CollapsiblePanel, CollapsibleTrigger } from "@ui-sdk/vue/collapsible";
import type { ChartSeries, ChartVerticalMarker } from "~~/shared/types/dashboard";
import { formatNumber } from "~~/shared/utils/format";

const props = defineProps<{
    open: boolean;
    timeZoneLabel: string;
    labels: string[];
    series: ChartSeries[];
    markers: ChartVerticalMarker[];
    loading: boolean;
    liveSynced: boolean;
    flush?: boolean;
    summary: {
        latestCpu: number | null;
        latestMemMb: number | null;
        peakMemMb: number | null;
    } | null;
}>();

const emit = defineEmits<{
    "update:open": [value: boolean];
}>();

const summaryText = computed(() => {
    const s = props.summary;
    if (!s) {
        return props.loading ? "Loading 1h metrics..." : "No recent samples";
    }
    const parts: string[] = [];
    if (s.latestCpu !== null) {
        parts.push(`${s.latestCpu.toFixed(3)} vCPU`);
    }
    if (s.latestMemMb !== null) {
        parts.push(`${formatNumber(s.latestMemMb)} MB`);
    }
    if (s.peakMemMb !== null) {
        parts.push(`Peak ${formatNumber(s.peakMemMb)} MB`);
    }
    return parts.join(" · ");
});
</script>

<template>
    <Collapsible
        :open="props.open"
        aria-label="Core CPU and memory load over the last hour"
        :class="
            props.flush
                ? 'border-b border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950'
                : 'rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950'
        "
        @update:open="emit('update:open', $event)"
    >
        <div
            class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 py-3"
            :class="props.flush ? 'px-4 sm:px-6' : 'px-4 sm:px-5'"
        >
            <CollapsibleTrigger
                class="group flex min-w-0 cursor-pointer flex-wrap items-center gap-x-2.5 gap-y-0.5 rounded text-left focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
            >
                <span class="inline-flex shrink-0 items-center gap-2 whitespace-nowrap">
                    <UIcon
                        name="i-ph-caret-down"
                        class="size-4 shrink-0 -rotate-90 text-neutral-500 group-data-open:rotate-0 dark:text-neutral-400"
                    />
                    <span
                        class="text-trim text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                    >
                        Core load (1h)
                    </span>
                    <span
                        v-if="liveSynced"
                        class="relative inline-flex size-2 shrink-0"
                        title="Synced every 60s while Live logs are active"
                    >
                        <span
                            class="voicett-status-ping absolute inline-flex h-full w-full rounded-full bg-emerald-500"
                        />
                        <span class="relative inline-flex size-2 rounded-full bg-emerald-500" />
                    </span>
                </span>
                <span
                    class="truncate text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    {{ summaryText }}
                </span>
            </CollapsibleTrigger>

            <ULink
                to="/admin/cost"
                class="inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded text-[13px]/5 font-medium text-neutral-500 transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:hover:text-white dark:focus-visible:outline-white"
            >
                <span>Billing &amp; ranges</span>
                <UIcon name="i-ph-arrow-right" class="size-3.5" />
            </ULink>
        </div>

        <CollapsiblePanel
            class="border-t border-neutral-100 px-4 py-4 sm:px-5 sm:pb-5 sm:pt-4 dark:border-neutral-900"
        >
            <LineChart
                title="CPU & Memory"
                :subtitle="`Last 1h · ${timeZoneLabel}`"
                :labels="labels"
                :series="series"
                unit="vCPU"
                right-unit="GB"
                :markers="markers"
                marker-legend-label="Deploy"
                :aspect-width="1040"
                :height="190"
                :loading="loading"
                embedded
            />
        </CollapsiblePanel>
    </Collapsible>
</template>
