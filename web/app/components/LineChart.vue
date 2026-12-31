<script setup lang="ts">
import type {
    ChartKpiItem,
    ChartPointHighlight,
    ChartReferenceLine,
    ChartSeries,
    ChartTooltipNote,
    ChartVerticalMarker,
} from "~~/shared/types/dashboard";

import type { ChartLegendItem } from "./ChartLegendItems.vue";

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
        flat?: boolean;
        yMaxOverride?: number;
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
        flat: false,
        yMaxOverride: undefined,
    },
);

const slots = useSlots();
const hasControlsSlot = computed(() => Boolean(slots.controls));
const hasKpis = computed(() => (props.kpis?.length ?? 0) > 0);
const reservesKpiStrip = computed(() => hasKpis.value || props.expectedKpis > 0);
const showLegendInSubRow = computed(() => hasControlsSlot.value || reservesKpiStrip.value);

const { canToggleLegend, hiddenSeriesIds, isSoleVisibleSeries, toggleSeries, visibleSeries } =
    useChartSeriesToggle(
        () => props.series,
        () => props.interactiveLegend,
    );

function toLegendItems(list: readonly ChartSeries[]): ChartLegendItem[] {
    return list.map((s) => ({
        id: s.id,
        label: s.label,
        color: s.color,
        dashed: s.dashed,
        fill: s.fill,
        detail: s.legendDetail,
    }));
}

const allLeftLegendSeries = computed(() => props.series.filter((s) => s.yAxis !== "right"));
const allRightLegendSeries = computed(() => props.series.filter((s) => s.yAxis === "right"));
const isDualAxis = computed(
    () => allLeftLegendSeries.value.length > 0 && allRightLegendSeries.value.length > 0,
);
const allLegendItems = computed(() => toLegendItems(props.series));
const leftLegendItems = computed(() =>
    toLegendItems(isDualAxis.value ? allLeftLegendSeries.value : props.series),
);
const rightLegendItems = computed(() => toLegendItems(allRightLegendSeries.value));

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
const markerLegendText = computed(() =>
    markerCount.value > 0 ? `${props.markerLegendLabel ?? "Deploy"} (${markerCount.value})` : null,
);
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
const animKey = computed(
    () => `${props.labels.length}-${props.labels[0] ?? ""}-${props.labels.at(-1) ?? ""}`,
);
</script>

<template>
    <component
        :is="embedded ? 'div' : 'section'"
        :class="
            embedded
                ? ''
                : flat
                  ? 'flex flex-col bg-white p-5 sm:p-6 dark:bg-neutral-950'
                  : 'flex flex-col rounded-xl border border-neutral-200 bg-white p-5 sm:p-6 dark:border-neutral-800 dark:bg-neutral-950'
        "
    >
        <div
            class="flex flex-wrap items-baseline justify-between gap-2"
            :class="reservesKpiStrip ? 'mb-3' : embedded ? 'mb-3' : 'mb-4'"
        >
            <div v-if="!embedded" class="flex flex-wrap items-baseline gap-2.5 whitespace-nowrap">
                <h2
                    class="text-[14px]/5 font-semibold tracking-[-0.01em] text-neutral-950 dark:text-white"
                >
                    {{ title }}
                </h2>
                <span
                    v-if="subtitle"
                    class="font-mono text-[12px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    {{ subtitle }}
                </span>
            </div>
            <span
                v-else-if="subtitle"
                class="font-mono whitespace-nowrap text-[12px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
            >
                {{ subtitle }}
            </span>

            <div v-if="hasControlsSlot" class="shrink-0">
                <slot name="controls" />
            </div>

            <div
                v-else-if="!showLegendInSubRow"
                class="flex flex-wrap items-center gap-x-3.5 gap-y-1 text-[12.5px]/5"
            >
                <ChartLegendItems
                    :items="allLegendItems"
                    variant="line"
                    :can-toggle="canToggleLegend"
                    :hidden-ids="hiddenSeriesIds"
                    :is-sole-visible="isSoleVisibleSeries"
                    :extra-badge="visibleExtraLegendBadge"
                    :marker-text="markerLegendText"
                    @toggle="toggleSeries"
                />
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
            class="mt-1.5 mb-3 flex flex-wrap items-center gap-x-4 gap-y-1.5 text-[12px]/4"
            :class="isDualAxis ? 'justify-between' : 'justify-start'"
        >
            <div data-axis-group="left" class="flex flex-wrap items-center gap-x-4 gap-y-1.5">
                <ChartLegendItems
                    :items="leftLegendItems"
                    variant="line"
                    :can-toggle="canToggleLegend"
                    :hidden-ids="hiddenSeriesIds"
                    :is-sole-visible="isSoleVisibleSeries"
                    :extra-badge="
                        visibleExtraLegendBadge &&
                        (!isDualAxis || visibleExtraLegendBadge.yAxis !== 'right')
                            ? visibleExtraLegendBadge
                            : null
                    "
                    :marker-text="!isDualAxis ? markerLegendText : null"
                    @toggle="toggleSeries"
                />
            </div>

            <div
                v-if="isDualAxis"
                data-axis-group="right"
                class="flex flex-wrap items-center gap-x-4 gap-y-1.5"
            >
                <ChartLegendItems
                    :items="rightLegendItems"
                    variant="line"
                    :can-toggle="canToggleLegend"
                    :hidden-ids="hiddenSeriesIds"
                    :is-sole-visible="isSoleVisibleSeries"
                    :extra-badge="
                        visibleExtraLegendBadge && visibleExtraLegendBadge.yAxis === 'right'
                            ? visibleExtraLegendBadge
                            : null
                    "
                    :marker-text="markerLegendText"
                    marker-position="start"
                    @toggle="toggleSeries"
                />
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

        <div
            v-else
            :key="animKey"
            :style="{ aspectRatio: `${chartWidth} / ${chartHeight}` }"
            class="voicett-anim-line w-full"
        >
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
                    :y-max-override="yMaxOverride"
                />
                <template #fallback>
                    <div class="flex h-full w-full items-end px-2 pb-4 pt-2" aria-hidden="true">
                        <USkeleton class="h-full w-full rounded-lg" />
                    </div>
                </template>
            </ClientOnly>
        </div>

        <slot name="footer" />
    </component>
</template>
