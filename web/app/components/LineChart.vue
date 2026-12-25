<script setup lang="ts">
import type { ChartSeries, ChartVerticalMarker } from "~~/shared/types/dashboard";

export type { ChartSeries, ChartVerticalMarker };

const props = defineProps<{
    title: string;
    subtitle?: string;
    labels: string[];
    tooltipLabels?: string[];
    series: ChartSeries[];
    unit?: string;
    rightUnit?: string;
    emptyValueLabel?: string;
    markers?: ChartVerticalMarker[];
    markerLegendLabel?: string;
    height?: number;
    aspectWidth?: number;
    loading?: boolean;
    embedded?: boolean;
}>();

const chartWidth = computed(() => props.aspectWidth ?? 640);
const chartHeight = computed(() => props.height ?? 196);
const aspectRatio = computed(() => chartWidth.value / chartHeight.value);
const markerCount = computed(() => props.markers?.length ?? 0);
const hasFiniteData = computed(() =>
    props.series.some((s) => s.values.some((v) => typeof v === "number" && Number.isFinite(v))),
);
const emptyStateDescription = computed(() => {
    if (props.labels.length > 0 && props.emptyValueLabel) {
        return `${props.emptyValueLabel} for this range.`;
    }
    return "No data for this range.";
});

const ChartLoadingPlaceholder = defineComponent({
    name: "LineChartLoadingPlaceholder",
    setup() {
        return () =>
            h(
                "div",
                {
                    class: "flex h-full w-full items-end px-2 pb-4 pt-2",
                    "aria-hidden": "true",
                },
                [
                    h("div", {
                        class: "h-full w-full animate-pulse rounded-lg bg-neutral-100 dark:bg-neutral-900",
                    }),
                ],
            );
    },
});

// Client-only dynamic import keeps @tanstack/charts (~318 KB raw) completely out of the
// Cloudflare Worker SSR bundle while preserving UChart and zero-CLS skeleton placeholders.
const AsyncChartCanvas = import.meta.client
    ? defineAsyncComponent({
          loader: () => import("./LineChartCanvas.client.vue"),
          delay: 0,
          loadingComponent: ChartLoadingPlaceholder,
      })
    : null;
</script>

<template>
    <component
        :is="embedded ? 'div' : 'section'"
        :class="
            embedded
                ? ''
                : 'rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950'
        "
    >
        <div
            class="flex flex-wrap items-baseline justify-between gap-2"
            :class="embedded ? 'mb-3' : 'mb-4'"
        >
            <div v-if="!embedded" class="flex items-baseline gap-2 whitespace-nowrap">
                <h2 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                    {{ title }}
                </h2>
                <span v-if="subtitle" class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                    {{ subtitle }}
                </span>
            </div>
            <span
                v-else-if="subtitle"
                class="whitespace-nowrap text-[13px]/5 text-neutral-500 dark:text-neutral-400"
            >
                {{ subtitle }}
            </span>

            <div class="flex flex-wrap items-center gap-3.5 text-[13px]/5">
                <span
                    v-for="s in series"
                    :key="s.id"
                    class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                >
                    <svg width="14" height="8" viewBox="0 0 14 8" aria-hidden="true">
                        <rect
                            x="0"
                            y="3"
                            width="14"
                            height="5"
                            :fill="s.color"
                            fill-opacity="0.18"
                        />
                        <line
                            x1="0"
                            y1="3"
                            x2="14"
                            y2="3"
                            :stroke="s.color"
                            stroke-width="1.75"
                            :stroke-dasharray="s.dashed ? '3 2' : undefined"
                        />
                    </svg>
                    <span class="text-trim">{{ s.label }}</span>
                </span>

                <span
                    v-if="markerCount > 0"
                    class="inline-flex items-center gap-1.5 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    <svg width="10" height="12" viewBox="0 0 10 12" aria-hidden="true">
                        <line
                            x1="5"
                            y1="1"
                            x2="5"
                            y2="11"
                            stroke="var(--chart-deploy)"
                            stroke-width="1.25"
                            stroke-dasharray="2.5 2"
                        />
                    </svg>
                    <span class="text-trim"
                        >{{ markerLegendLabel ?? "Deploy" }} ({{ markerCount }})</span
                    >
                </span>
            </div>
        </div>

        <div
            v-if="loading && labels.length === 0"
            :style="{ aspectRatio: `${chartWidth} / ${chartHeight}` }"
            class="flex w-full items-end px-2 pb-4 pt-2"
            aria-hidden="true"
        >
            <USkeleton class="h-full w-full rounded-lg" />
        </div>

        <div
            v-else-if="labels.length === 0 || !hasFiniteData"
            :style="{ aspectRatio: `${chartWidth} / ${chartHeight}` }"
            class="flex w-full items-center justify-center"
        >
            <AdminEmptyState :description="emptyStateDescription" padding-class="p-0" />
        </div>

        <div v-else :style="{ aspectRatio: `${chartWidth} / ${chartHeight}` }" class="w-full">
            <ClientOnly>
                <component
                    :is="AsyncChartCanvas"
                    v-if="AsyncChartCanvas"
                    :title="title"
                    :labels="labels"
                    :tooltip-labels="tooltipLabels"
                    :series="series"
                    :unit="unit"
                    :right-unit="rightUnit"
                    :empty-value-label="emptyValueLabel"
                    :markers="markers"
                    :aspect-ratio="aspectRatio"
                />
                <template #fallback>
                    <div class="flex h-full w-full items-end px-2 pb-4 pt-2" aria-hidden="true">
                        <USkeleton class="h-full w-full rounded-lg" />
                    </div>
                </template>
            </ClientOnly>
        </div>
    </component>
</template>
