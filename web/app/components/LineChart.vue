<script setup lang="ts">
import { computed, defineAsyncComponent, defineComponent, h } from "vue";

export interface ChartSeries {
    id: string;
    label: string;
    color: string;
    values: number[];
    fill?: boolean;
    dashed?: boolean;
    yAxis?: "left" | "right";
    unit?: string;
}

export interface ChartVerticalMarker {
    id: string;
    x: number;
    label: string;
    detail?: string;
}

const props = defineProps<{
    title: string;
    subtitle?: string;
    labels: string[];
    series: ChartSeries[];
    unit?: string;
    rightUnit?: string;
    markers?: ChartVerticalMarker[];
    markerLegendLabel?: string;
    height?: number;
    aspectWidth?: number;
    loading?: boolean;
}>();

const chartWidth = computed(() => props.aspectWidth ?? 640);
const chartHeight = computed(() => props.height ?? 196);
const aspectRatio = computed(() => chartWidth.value / chartHeight.value);
const markerCount = computed(() => props.markers?.length ?? 0);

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
    <section
        class="rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex flex-wrap items-baseline justify-between gap-2">
            <div class="flex items-baseline gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    {{ title }}
                </h2>
                <span
                    v-if="subtitle"
                    class="text-[12px] text-neutral-400 dark:text-neutral-500"
                >
                    {{ subtitle }}
                </span>
            </div>

            <div class="flex flex-wrap items-center gap-4 text-[13px]">
                <span
                    v-for="s in series"
                    :key="s.id"
                    class="inline-flex items-center gap-1.5 text-neutral-500 dark:text-neutral-400"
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
                    <span>{{ s.label }}</span>
                </span>

                <span
                    v-if="markerCount > 0"
                    class="inline-flex items-center gap-1.5 tabular-nums text-neutral-500 dark:text-neutral-400"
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
                    <span>{{ markerLegendLabel ?? "Deploy" }} ({{ markerCount }})</span>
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
            v-else-if="labels.length === 0"
            :style="{ aspectRatio: `${chartWidth} / ${chartHeight}` }"
            class="flex w-full items-center justify-center"
        >
            <UEmpty
                variant="naked"
                description="No data for this range."
                :ui="{
                    root: 'p-0',
                    description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                }"
            />
        </div>

        <div
            v-else
            :style="{ aspectRatio: `${chartWidth} / ${chartHeight}` }"
            class="w-full"
        >
            <ClientOnly>
                <component
                    :is="AsyncChartCanvas"
                    v-if="AsyncChartCanvas"
                    :title="title"
                    :labels="labels"
                    :series="series"
                    :unit="unit"
                    :right-unit="rightUnit"
                    :markers="markers"
                    :aspect-ratio="aspectRatio"
                />
                <template #fallback>
                    <div
                        class="flex h-full w-full items-end px-2 pb-4 pt-2"
                        aria-hidden="true"
                    >
                        <USkeleton class="h-full w-full rounded-lg" />
                    </div>
                </template>
            </ClientOnly>
        </div>
    </section>
</template>
