<script setup lang="ts">
import type {
    ChartKpiItem,
    ChartPointHighlight,
    ChartReferenceLine,
    ChartSeries,
    ChartTooltipNote,
    ChartVerticalMarker,
} from "~~/shared/types/dashboard";

export type { ChartSeries, ChartVerticalMarker };

const props = withDefaults(
    defineProps<{
        title: string;
        subtitle?: string;
        labels: string[];
        tooltipLabels?: string[];
        series: ChartSeries[];
        unit?: string;
        rightUnit?: string;
        leftAxisPrefix?: string;
        compactTicks?: boolean;
        emptyValueLabel?: string;
        markers?: ChartVerticalMarker[];
        markerLegendLabel?: string;
        referenceLines?: readonly ChartReferenceLine[];
        pointHighlights?: readonly ChartPointHighlight[];
        tooltipFootnotes?: readonly (readonly ChartTooltipNote[] | null)[];
        kpis?: readonly ChartKpiItem[];
        expectedKpis?: number;
        extraLegendBadge?: { label: string; dotColor: string; yAxis?: "left" | "right" } | null;
        interactiveLegend?: boolean;
        height?: number;
        aspectWidth?: number;
        loading?: boolean;
        embedded?: boolean;
    }>(),
    {
        subtitle: undefined,
        tooltipLabels: undefined,
        unit: undefined,
        rightUnit: undefined,
        leftAxisPrefix: undefined,
        compactTicks: false,
        emptyValueLabel: undefined,
        markers: undefined,
        markerLegendLabel: undefined,
        referenceLines: undefined,
        pointHighlights: undefined,
        tooltipFootnotes: undefined,
        kpis: undefined,
        expectedKpis: 0,
        extraLegendBadge: null,
        interactiveLegend: true,
        height: undefined,
        aspectWidth: undefined,
        loading: false,
        embedded: false,
    },
);

const slots = useSlots();
const hasControlsSlot = computed(() => Boolean(slots.controls));
const hasKpis = computed(() => (props.kpis?.length ?? 0) > 0);
const reservesKpiStrip = computed(() => hasKpis.value || props.expectedKpis > 0);
const showLegendInSubRow = computed(() => hasControlsSlot.value || reservesKpiStrip.value);
const canToggleLegend = computed(() => props.interactiveLegend && props.series.length > 1);

const hiddenSeriesIds = ref<ReadonlySet<string>>(new Set());

const seriesIdSignature = computed(() => props.series.map((s) => s.id).join("|"));
watch(seriesIdSignature, () => {
    if (hiddenSeriesIds.value.size > 0) {
        hiddenSeriesIds.value = new Set();
    }
});

function isSoleVisibleSeries(id: string): boolean {
    return (
        canToggleLegend.value &&
        !hiddenSeriesIds.value.has(id) &&
        props.series.length - hiddenSeriesIds.value.size === 1
    );
}

function toggleSeries(id: string): void {
    if (!canToggleLegend.value) {
        return;
    }
    const next = new Set(hiddenSeriesIds.value);
    if (next.has(id)) {
        next.delete(id);
    } else if (props.series.length - next.size <= 1) {
        // Clicking the sole remaining visible series restores all series.
        next.clear();
    } else {
        next.add(id);
    }
    hiddenSeriesIds.value = next;
}

const visibleSeries = computed<ChartSeries[]>(() => {
    if (hiddenSeriesIds.value.size === 0) {
        return props.series;
    }
    const filtered = props.series.filter((s) => !hiddenSeriesIds.value.has(s.id));
    return filtered.length > 0 ? filtered : props.series;
});

const allLeftLegendSeries = computed(() => props.series.filter((s) => s.yAxis !== "right"));
const allRightLegendSeries = computed(() => props.series.filter((s) => s.yAxis === "right"));
const isDualAxis = computed(
    () => allLeftLegendSeries.value.length > 0 && allRightLegendSeries.value.length > 0,
);

const visibleLeftSeries = computed(() => visibleSeries.value.filter((s) => s.yAxis !== "right"));
const visibleRightSeries = computed(() => visibleSeries.value.filter((s) => s.yAxis === "right"));
const promotedRightToLeft = computed(
    () => visibleLeftSeries.value.length === 0 && visibleRightSeries.value.length > 0,
);

const visibleExtraLegendBadge = computed(() => {
    const badge = props.extraLegendBadge;
    if (!badge) {
        return null;
    }
    if (badge.yAxis === "left" && visibleLeftSeries.value.length === 0) {
        return null;
    }
    if (badge.yAxis === "right" && visibleRightSeries.value.length === 0) {
        return null;
    }
    return badge;
});

const chartWidth = computed(() => props.aspectWidth ?? 640);
const chartHeight = computed(() => props.height ?? 196);
const aspectRatio = computed(() => chartWidth.value / chartHeight.value);
const markerCount = computed(() => props.markers?.length ?? 0);
const hasFiniteData = computed(() =>
    props.series.some((s) => s.values.some((v) => typeof v === "number" && Number.isFinite(v))),
);
const visibleHasFiniteData = computed(() =>
    visibleSeries.value.some((s) =>
        s.values.some((v) => typeof v === "number" && Number.isFinite(v)),
    ),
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
            class="flex flex-wrap items-center justify-between gap-2"
            :class="reservesKpiStrip ? 'mb-3' : embedded ? 'mb-3' : 'mb-4'"
        >
            <div v-if="!embedded" class="flex flex-wrap items-baseline gap-2 whitespace-nowrap">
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

            <div v-if="hasControlsSlot" class="-my-1 -me-1 shrink-0">
                <slot name="controls" />
            </div>

            <div
                v-else-if="!showLegendInSubRow"
                class="flex flex-wrap items-center gap-x-3.5 gap-y-1 text-[13px]/5"
            >
                <template v-for="s in series" :key="s.id">
                    <button
                        v-if="canToggleLegend"
                        type="button"
                        :aria-pressed="!hiddenSeriesIds.has(s.id)"
                        :title="isSoleVisibleSeries(s.id) ? 'Show all series' : undefined"
                        class="touch-target inline-flex cursor-pointer items-center gap-1.5 whitespace-nowrap rounded-xs transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:hover:text-white dark:focus-visible:outline-white"
                        :class="
                            hiddenSeriesIds.has(s.id)
                                ? 'text-neutral-500 line-through dark:text-neutral-400'
                                : 'text-neutral-700 dark:text-neutral-300'
                        "
                        @click="toggleSeries(s.id)"
                    >
                        <svg
                            width="14"
                            height="8"
                            viewBox="0 0 14 8"
                            aria-hidden="true"
                            :class="hiddenSeriesIds.has(s.id) ? 'opacity-35' : ''"
                        >
                            <rect
                                v-if="s.fill !== false"
                                x="0"
                                y="3"
                                width="14"
                                height="5"
                                :fill="s.color"
                                :fill-opacity="s.dashed ? 0.08 : 0.18"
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
                        <span
                            v-if="s.legendDetail"
                            class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
                        >
                            {{ s.legendDetail }}
                        </span>
                    </button>
                    <span
                        v-else
                        class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                    >
                        <svg width="14" height="8" viewBox="0 0 14 8" aria-hidden="true">
                            <rect
                                v-if="s.fill !== false"
                                x="0"
                                y="3"
                                width="14"
                                height="5"
                                :fill="s.color"
                                :fill-opacity="s.dashed ? 0.08 : 0.18"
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
                        <span
                            v-if="s.legendDetail"
                            class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
                        >
                            {{ s.legendDetail }}
                        </span>
                    </span>
                </template>

                <span
                    v-if="visibleExtraLegendBadge"
                    class="inline-flex items-center gap-1.5 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    <span
                        class="size-1.5 shrink-0 rounded-full"
                        :style="{ backgroundColor: visibleExtraLegendBadge.dotColor }"
                        aria-hidden="true"
                    />
                    <span class="text-trim">{{ visibleExtraLegendBadge.label }}</span>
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

        <ChartKpiStrip
            v-if="reservesKpiStrip"
            :items="kpis ?? []"
            :loading="loading && labels.length === 0"
            :skeleton-count="expectedKpis"
            :embedded="embedded"
        />

        <!-- Sub-row legend: splits left-axis series to the left and right-axis series to the right on dual-axis charts -->
        <div
            v-if="showLegendInSubRow"
            data-chart-legend
            class="mt-2 mb-3 flex flex-wrap items-center gap-x-4 gap-y-1.5 text-[12px]/4"
            :class="isDualAxis ? 'justify-between' : 'justify-start'"
        >
            <div data-axis-group="left" class="flex flex-wrap items-center gap-x-4 gap-y-1.5">
                <template
                    v-for="s in isDualAxis ? allLeftLegendSeries : series"
                    :key="`sub-${s.id}`"
                >
                    <button
                        v-if="canToggleLegend"
                        type="button"
                        :aria-pressed="!hiddenSeriesIds.has(s.id)"
                        :title="isSoleVisibleSeries(s.id) ? 'Show all series' : undefined"
                        class="touch-target inline-flex cursor-pointer items-center gap-1.5 whitespace-nowrap rounded-xs transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:hover:text-white dark:focus-visible:outline-white"
                        :class="
                            hiddenSeriesIds.has(s.id)
                                ? 'text-neutral-500 line-through dark:text-neutral-400'
                                : 'text-neutral-700 dark:text-neutral-300'
                        "
                        @click="toggleSeries(s.id)"
                    >
                        <svg
                            width="14"
                            height="8"
                            viewBox="0 0 14 8"
                            aria-hidden="true"
                            :class="hiddenSeriesIds.has(s.id) ? 'opacity-35' : ''"
                        >
                            <rect
                                v-if="s.fill !== false"
                                x="0"
                                y="3"
                                width="14"
                                height="5"
                                :fill="s.color"
                                :fill-opacity="s.dashed ? 0.08 : 0.18"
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
                        <span
                            v-if="s.legendDetail"
                            class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
                        >
                            {{ s.legendDetail }}
                        </span>
                    </button>
                    <span
                        v-else
                        class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                    >
                        <svg width="14" height="8" viewBox="0 0 14 8" aria-hidden="true">
                            <rect
                                v-if="s.fill !== false"
                                x="0"
                                y="3"
                                width="14"
                                height="5"
                                :fill="s.color"
                                :fill-opacity="s.dashed ? 0.08 : 0.18"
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
                        <span
                            v-if="s.legendDetail"
                            class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
                        >
                            {{ s.legendDetail }}
                        </span>
                    </span>
                </template>

                <span
                    v-if="
                        visibleExtraLegendBadge &&
                        (!isDualAxis || visibleExtraLegendBadge.yAxis !== 'right')
                    "
                    class="inline-flex items-center gap-1.5 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    <span
                        class="size-1.5 shrink-0 rounded-full"
                        :style="{ backgroundColor: visibleExtraLegendBadge.dotColor }"
                        aria-hidden="true"
                    />
                    <span class="text-trim">{{ visibleExtraLegendBadge.label }}</span>
                </span>

                <span
                    v-if="!isDualAxis && markerCount > 0"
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

            <div
                v-if="isDualAxis"
                data-axis-group="right"
                class="flex flex-wrap items-center gap-x-4 gap-y-1.5"
            >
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

                <template v-for="s in allRightLegendSeries" :key="`sub-r-${s.id}`">
                    <button
                        v-if="canToggleLegend"
                        type="button"
                        :aria-pressed="!hiddenSeriesIds.has(s.id)"
                        :title="isSoleVisibleSeries(s.id) ? 'Show all series' : undefined"
                        class="touch-target inline-flex cursor-pointer items-center gap-1.5 whitespace-nowrap rounded-xs transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:hover:text-white dark:focus-visible:outline-white"
                        :class="
                            hiddenSeriesIds.has(s.id)
                                ? 'text-neutral-500 line-through dark:text-neutral-400'
                                : 'text-neutral-700 dark:text-neutral-300'
                        "
                        @click="toggleSeries(s.id)"
                    >
                        <svg
                            width="14"
                            height="8"
                            viewBox="0 0 14 8"
                            aria-hidden="true"
                            :class="hiddenSeriesIds.has(s.id) ? 'opacity-35' : ''"
                        >
                            <rect
                                v-if="s.fill !== false"
                                x="0"
                                y="3"
                                width="14"
                                height="5"
                                :fill="s.color"
                                :fill-opacity="s.dashed ? 0.08 : 0.18"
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
                        <span
                            v-if="s.legendDetail"
                            class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
                        >
                            {{ s.legendDetail }}
                        </span>
                    </button>
                    <span
                        v-else
                        class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                    >
                        <svg width="14" height="8" viewBox="0 0 14 8" aria-hidden="true">
                            <rect
                                v-if="s.fill !== false"
                                x="0"
                                y="3"
                                width="14"
                                height="5"
                                :fill="s.color"
                                :fill-opacity="s.dashed ? 0.08 : 0.18"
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
                        <span
                            v-if="s.legendDetail"
                            class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
                        >
                            {{ s.legendDetail }}
                        </span>
                    </span>
                </template>

                <span
                    v-if="visibleExtraLegendBadge && visibleExtraLegendBadge.yAxis === 'right'"
                    class="inline-flex items-center gap-1.5 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    <span
                        class="size-1.5 shrink-0 rounded-full"
                        :style="{ backgroundColor: visibleExtraLegendBadge.dotColor }"
                        aria-hidden="true"
                    />
                    <span class="text-trim">{{ visibleExtraLegendBadge.label }}</span>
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

        <div
            v-else-if="!visibleHasFiniteData"
            :style="{ aspectRatio: `${chartWidth} / ${chartHeight}` }"
            class="flex w-full items-center justify-center"
        >
            <AdminEmptyState description="No samples for selected series." padding-class="p-0" />
        </div>

        <div v-else :style="{ aspectRatio: `${chartWidth} / ${chartHeight}` }" class="w-full">
            <ClientOnly>
                <component
                    :is="AsyncChartCanvas"
                    v-if="AsyncChartCanvas"
                    :title="title"
                    :labels="labels"
                    :tooltip-labels="tooltipLabels"
                    :series="visibleSeries"
                    :unit="unit"
                    :right-unit="rightUnit"
                    :left-axis-prefix="promotedRightToLeft ? undefined : leftAxisPrefix"
                    :compact-ticks="compactTicks"
                    :empty-value-label="emptyValueLabel"
                    :markers="markers"
                    :reference-lines="referenceLines"
                    :point-highlights="pointHighlights"
                    :tooltip-footnotes="tooltipFootnotes"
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
