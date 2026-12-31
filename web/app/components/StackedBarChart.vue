<script setup lang="ts">
import type { CSSProperties } from "vue";
import type {
    ChartKpiItem,
    ChartKpiTone,
    ChartTooltipNote,
    StackedBarSeries,
} from "~~/shared/types/dashboard";
import {
    computeNiceMax,
    computeXTickValues,
    computeYAxisTicks,
    formatPointValue,
    formatYAxisTick,
} from "~~/shared/utils/chart-format";

import type { ChartLegendBadge, ChartLegendItem } from "./ChartLegendItems.vue";

export type { StackedBarSeries };

interface BarSegmentRect {
    id: string;
    color: string;
    path: string;
}

interface ComputedSlotBar {
    idx: number;
    slotX: number;
    slotWidth: number;
    barCenterX: number;
    topY: number;
    total: number;
    hasError: boolean;
    segments: BarSegmentRect[];
}

const props = withDefaults(
    defineProps<{
        title: string;
        subtitle?: string;
        labels: string[];
        tooltipLabels?: string[];
        series: StackedBarSeries[];
        unit?: string;
        valuePrefix?: string;
        emptyValueLabel?: string;
        kpis?: readonly ChartKpiItem[];
        expectedKpis?: number;
        showPercentInTooltip?: boolean;
        showLegendShare?: boolean;
        interactiveLegend?: boolean;
        errorCounts?: readonly number[];
        tooltipFootnotes?: readonly (readonly ChartTooltipNote[] | null)[];
        height?: number;
        aspectWidth?: number;
        loading?: boolean;
        flat?: boolean;
    }>(),
    {
        subtitle: undefined,
        tooltipLabels: undefined,
        unit: undefined,
        valuePrefix: undefined,
        emptyValueLabel: undefined,
        kpis: undefined,
        expectedKpis: 0,
        showPercentInTooltip: false,
        showLegendShare: false,
        interactiveLegend: true,
        errorCounts: undefined,
        tooltipFootnotes: undefined,
        height: undefined,
        aspectWidth: undefined,
        loading: false,
        flat: false,
    },
);

const slots = useSlots();
const hasControlsSlot = computed(() => Boolean(slots.controls));
const hasKpis = computed(() => (props.kpis?.length ?? 0) > 0);
const reservesKpiStrip = computed(() => hasKpis.value || props.expectedKpis > 0);
const showLegendInSubRow = computed(() => hasControlsSlot.value || reservesKpiStrip.value);

const {
    canToggleLegend,
    hiddenSeriesIds,
    isFiltered,
    isSoleVisibleSeries,
    toggleSeries,
    visibleSeries,
} = useChartSeriesToggle(
    () => props.series,
    () => props.interactiveLegend,
);

const seriesShareLabels = computed<Map<string, string>>(() => {
    const totalsBySeries = new Map<string, number>();
    let grandTotal = 0;
    for (const s of props.series) {
        let sum = 0;
        for (const v of s.values) {
            if (typeof v === "number" && Number.isFinite(v) && v > 0) {
                sum += v;
            }
        }
        totalsBySeries.set(s.id, sum);
        grandTotal += sum;
    }
    const shares = new Map<string, string>();
    for (const [id, sum] of totalsBySeries) {
        if (grandTotal <= 0 || sum <= 0) {
            shares.set(id, "0%");
            continue;
        }
        const pct = (sum / grandTotal) * 100;
        shares.set(id, pct < 0.5 ? "<1%" : `${Math.round(pct)}%`);
    }
    return shares;
});

// Hide unfiltered error overlays when series are filtered so slot totals and badges stay consistent.
const hasAnyErrorSlot = computed(
    () =>
        !isFiltered.value &&
        Boolean(props.errorCounts?.some((n) => typeof n === "number" && n > 0)),
);

const legendItems = computed<ChartLegendItem[]>(() =>
    props.series.map((s) => ({
        id: s.id,
        label: s.label,
        color: s.color,
        detail: props.showLegendShare ? (seriesShareLabels.value.get(s.id) ?? "0%") : undefined,
    })),
);

const errorSlotBadge = computed<ChartLegendBadge | null>(() =>
    hasAnyErrorSlot.value ? { label: "Error slot", dotColor: "var(--chart-err)" } : null,
);

const chartWidth = computed(() => props.aspectWidth ?? 640);
const chartHeight = computed(() => props.height ?? 196);
const renderedSize = shallowRef<{ width: number; height: number } | null>(null);
const svgWidth = computed(() => renderedSize.value?.width ?? chartWidth.value);
const svgHeight = computed(() => renderedSize.value?.height ?? chartHeight.value);
const marginTop = 14;
const marginRight = 16;
const marginBottom = 26;

const unfilteredTotals = computed<number[]>(() =>
    props.labels.map((_, idx) => {
        let sum = 0;
        for (const s of props.series) {
            const v = s.values[idx];
            if (typeof v === "number" && Number.isFinite(v) && v > 0) {
                sum += v;
            }
        }
        return sum;
    }),
);

const totals = computed<number[]>(() =>
    props.labels.map((_, idx) => {
        let sum = 0;
        for (const s of visibleSeries.value) {
            const v = s.values[idx];
            if (typeof v === "number" && Number.isFinite(v) && v > 0) {
                sum += v;
            }
        }
        return sum;
    }),
);

const yMax = computed(() => computeNiceMax([{ values: totals.value }]));
const yTicks = computed(() => computeYAxisTicks(yMax.value));
const xTickValues = computed(() =>
    computeXTickValues(props.labels.length, svgWidth.value < 440 ? 3 : 5),
);

const marginLeft = computed(() => {
    let maxChars = 1;
    for (const tick of yTicks.value) {
        const len = formatYAxisTick(tick, yMax.value, {
            compact: true,
            prefix: props.valuePrefix,
        }).length;
        if (len > maxChars) {
            maxChars = len;
        }
    }
    return Math.max(40, Math.ceil(maxChars * 7.5) + 14);
});

const plotWidth = computed(() => Math.max(1, svgWidth.value - marginLeft.value - marginRight));
const plotHeight = computed(() => Math.max(1, svgHeight.value - marginTop - marginBottom));

function buildTopRoundedBarPath(
    x: number,
    y: number,
    width: number,
    height: number,
    isTop: boolean,
): string {
    const r = Math.min(2, width / 2, height);
    const x0 = x;
    const x1 = x + width;
    const y0 = y;
    const y1 = y + height;
    if (!isTop || r < 0.5) {
        return `M${x0.toFixed(1)},${y0.toFixed(1)} H${x1.toFixed(1)} V${y1.toFixed(1)} H${x0.toFixed(1)} Z`;
    }
    return [
        `M${x0.toFixed(1)},${y1.toFixed(1)}`,
        `V${(y0 + r).toFixed(1)}`,
        `Q${x0.toFixed(1)},${y0.toFixed(1)} ${(x0 + r).toFixed(1)},${y0.toFixed(1)}`,
        `H${(x1 - r).toFixed(1)}`,
        `Q${x1.toFixed(1)},${y0.toFixed(1)} ${x1.toFixed(1)},${(y0 + r).toFixed(1)}`,
        `V${y1.toFixed(1)}`,
        "Z",
    ].join(" ");
}

const slotBars = computed<ComputedSlotBar[]>(() => {
    const count = props.labels.length;
    if (count === 0) {
        return [];
    }
    const leftPad = marginLeft.value;
    const slotWidth = plotWidth.value / count;
    const barWidth = Math.min(26, Math.max(2, slotWidth * 0.66));
    const maxV = yMax.value;
    const baseY = marginTop + plotHeight.value;

    const bars: ComputedSlotBar[] = [];
    for (let i = 0; i < count; i++) {
        const slotX = leftPad + i * slotWidth;
        const barX = slotX + (slotWidth - barWidth) / 2;
        const barCenterX = barX + barWidth / 2;
        const total = totals.value[i] ?? 0;

        const nonZero: Array<{ id: string; color: string; value: number }> = [];
        for (const s of visibleSeries.value) {
            const raw = s.values[i];
            if (typeof raw === "number" && Number.isFinite(raw) && raw > 0) {
                nonZero.push({ id: s.id, color: s.color, value: raw });
            }
        }

        const segments: BarSegmentRect[] = [];
        let cursorY = baseY;
        for (let j = 0; j < nonZero.length; j++) {
            const seg = nonZero[j]!;
            const rawHeight = (seg.value / maxV) * plotHeight.value;
            const segHeight = Math.max(1, rawHeight);
            const y = Math.max(marginTop, cursorY - segHeight);
            const clampedHeight = Math.max(0, cursorY - y);
            segments.push({
                id: seg.id,
                color: seg.color,
                path: buildTopRoundedBarPath(
                    barX,
                    y,
                    barWidth,
                    clampedHeight,
                    j === nonZero.length - 1,
                ),
            });
            cursorY = y;
        }

        const errCount = !isFiltered.value ? (props.errorCounts?.[i] ?? 0) : 0;
        bars.push({
            idx: i,
            slotX,
            slotWidth,
            barCenterX,
            topY: cursorY,
            total,
            hasError: errCount > 0,
            segments,
        });
    }
    return bars;
});

function yPos(val: number): number {
    return marginTop + plotHeight.value - (val / yMax.value) * plotHeight.value;
}

function xTickPos(idx: number): number {
    const count = props.labels.length;
    if (count <= 0) {
        return marginLeft.value;
    }
    const slotWidth = plotWidth.value / count;
    return marginLeft.value + (idx + 0.5) * slotWidth;
}

function xTickAnchor(idx: number): "start" | "middle" | "end" {
    if (idx === 0) {
        return "start";
    }
    if (idx === props.labels.length - 1) {
        return "end";
    }
    return "middle";
}

const containerRef = ref<HTMLElement | null>(null);
const svgRef = ref<SVGSVGElement | null>(null);

function updateRenderedSize(el: HTMLElement): void {
    const rect = el.getBoundingClientRect();
    const width = Math.round(rect.width);
    const height = Math.round(rect.height);
    if (width < 160 || height < 80) {
        return;
    }
    const prev = renderedSize.value;
    if (!prev || prev.width !== width || prev.height !== height) {
        renderedSize.value = { width, height };
    }
}

const { activeIndex, onPointerEnter, onPointerMove, onPointerLeave, onClick, onKeyDown, onBlur } =
    useLinearSlotInteraction({
        containerRef,
        interactionElRef: svgRef,
        slotCount: () => props.labels.length,
        resetKey: () => props.labels,
        onResize: updateRenderedSize,
        resolveIndex: (clientX, rect, count) => {
            const svgX = ((clientX - rect.left) / rect.width) * svgWidth.value;
            if (svgX < marginLeft.value || svgX > svgWidth.value - marginRight) {
                return null;
            }
            const slotWidth = plotWidth.value / count;
            const idx = Math.floor((svgX - marginLeft.value) / slotWidth);
            return Math.min(count - 1, Math.max(0, idx));
        },
    });

function noteToneClass(tone: ChartKpiTone | undefined): string {
    switch (tone) {
        case "error":
            return "font-medium text-rose-700 dark:text-rose-400";
        case "warn":
            return "font-medium text-amber-700 dark:text-amber-400";
        case "ok":
            return "font-medium text-emerald-700 dark:text-emerald-400";
        default:
            return "text-neutral-500 dark:text-neutral-400";
    }
}

const activeSlot = computed(() => {
    const idx = activeIndex.value;
    if (idx === null || idx < 0 || idx >= props.labels.length) {
        return null;
    }
    const label = props.tooltipLabels?.[idx] ?? props.labels[idx] ?? "";
    const total = totals.value[idx] ?? 0;
    const unfilteredTotal = unfilteredTotals.value[idx] ?? 0;
    const rows = visibleSeries.value.map((s) => {
        const val = s.values[idx];
        const safeVal = typeof val === "number" && Number.isFinite(val) && val > 0 ? val : 0;
        const rawPct = total > 0 ? (safeVal / total) * 100 : 0;
        const pctLabel =
            safeVal <= 0 || total <= 0 ? "0%" : rawPct < 0.5 ? "<1%" : `${Math.round(rawPct)}%`;
        return {
            id: s.id,
            label: s.label,
            color: s.color,
            rawValue: safeVal,
            pctLabel,
            value: formatPointValue(safeVal, props.unit, props.valuePrefix),
        };
    });
    const footnotes = isFiltered.value ? [] : (props.tooltipFootnotes?.[idx] ?? []);
    const emptyText =
        isFiltered.value && unfilteredTotal > 0
            ? "Hidden by series filter"
            : (props.emptyValueLabel ?? "No requests");
    return { idx, label, total, rows, footnotes, emptyText };
});

const tooltipStyle = computed<CSSProperties>(() => {
    const idx = activeIndex.value;
    if (idx === null || props.labels.length === 0) {
        return {};
    }
    const xPct = (xTickPos(idx) / svgWidth.value) * 100;
    return computeHorizontalTooltipStyle(xPct, {
        flipThreshold: 58,
        maxRight: 78,
        maxLeft: 68,
        minEdge: 1,
        offset: 2,
    });
});

const srAnnouncement = computed(() => {
    const slot = activeSlot.value;
    if (!slot) {
        return "";
    }
    if (slot.total <= 0) {
        return `${slot.label}: ${slot.emptyText}`;
    }
    const breakdown = slot.rows
        .filter((r) => r.rawValue > 0)
        .map((r) => `${r.label} ${r.value}`)
        .join(", ");
    return `${slot.label}: Total ${formatPointValue(slot.total, props.unit, props.valuePrefix)} (${breakdown})`;
});
function barAnimStyle(idx: number): CSSProperties {
    const count = Math.max(1, slotBars.value.length - 1);
    const delayMs = Math.min(240, Math.round((idx / count) * 220));
    return { "--d": `${delayMs}ms` } as CSSProperties;
}

const animEpoch = computed(() => `${props.labels.length}-${props.labels[0] ?? ""}`);
</script>

<template>
    <section
        class="flex flex-col bg-white p-5 sm:p-6 dark:bg-neutral-950"
        :class="props.flat ? '' : 'rounded-xl border border-neutral-200 dark:border-neutral-800'"
    >
        <div
            class="flex flex-wrap items-baseline justify-between gap-2"
            :class="reservesKpiStrip ? 'mb-3' : 'mb-4'"
        >
            <div class="flex flex-wrap items-baseline gap-2.5 whitespace-nowrap">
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

            <div v-if="hasControlsSlot" class="shrink-0">
                <slot name="controls" />
            </div>

            <div
                v-else-if="!showLegendInSubRow"
                class="flex flex-wrap items-center gap-x-3.5 gap-y-1 text-[12.5px]/5"
            >
                <ChartLegendItems
                    :items="legendItems"
                    variant="bar"
                    :can-toggle="canToggleLegend"
                    :hidden-ids="hiddenSeriesIds"
                    :is-sole-visible="isSoleVisibleSeries"
                    :extra-badge="errorSlotBadge"
                    @toggle="toggleSeries"
                />
            </div>
        </div>

        <ChartKpiStrip
            v-if="reservesKpiStrip"
            :items="kpis ?? []"
            :loading="loading && labels.length === 0"
            :skeleton-count="expectedKpis"
        />

        <div
            v-if="showLegendInSubRow"
            class="mt-1.5 mb-3 flex flex-wrap items-center gap-x-4 gap-y-1.5 text-[12px]/4"
        >
            <ChartLegendItems
                :items="legendItems"
                variant="bar"
                :can-toggle="canToggleLegend"
                :hidden-ids="hiddenSeriesIds"
                :is-sole-visible="isSoleVisibleSeries"
                :extra-badge="errorSlotBadge"
                @toggle="toggleSeries"
            />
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
            <AdminEmptyState description="No data for this range." padding-class="p-0" />
        </div>

        <div
            v-else
            ref="containerRef"
            :style="{ aspectRatio: `${chartWidth} / ${chartHeight}` }"
            class="relative min-h-33 w-full"
            @pointerleave="onPointerLeave"
        >
            <svg
                ref="svgRef"
                :viewBox="`0 0 ${svgWidth} ${svgHeight}`"
                class="block h-full w-full select-none rounded-md tabular-nums focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                role="img"
                tabindex="0"
                :aria-label="`${title}. Use left and right arrow keys to inspect time slots.`"
                @pointerenter="onPointerEnter"
                @pointermove="onPointerMove"
                @click="onClick"
                @keydown="onKeyDown"
                @blur="onBlur"
            >
                <!-- Horizontal gridlines & Y ticks -->
                <g v-for="tick in yTicks" :key="`y-${tick}`">
                    <line
                        :x1="marginLeft"
                        :x2="svgWidth - marginRight"
                        :y1="yPos(tick)"
                        :y2="yPos(tick)"
                        stroke="var(--ui-border)"
                        :stroke-opacity="tick === 0 ? 1 : 0.55"
                        stroke-width="1"
                    />
                    <text
                        :x="marginLeft - 8"
                        :y="yPos(tick) + 4"
                        text-anchor="end"
                        class="fill-neutral-500 font-mono text-[11px] dark:fill-neutral-400"
                    >
                        {{ formatYAxisTick(tick, yMax, { compact: true, prefix: valuePrefix }) }}
                    </text>
                </g>

                <!-- Active slot hover column -->
                <rect
                    v-if="activeIndex !== null && slotBars[activeIndex]"
                    :x="slotBars[activeIndex]!.slotX"
                    :y="marginTop"
                    :width="slotBars[activeIndex]!.slotWidth"
                    :height="plotHeight"
                    fill="var(--ui-bg-muted)"
                    fill-opacity="0.8"
                    class="pointer-events-none"
                />

                <!-- Stacked bar segments -->
                <g
                    v-for="bar in slotBars"
                    :key="`bar-${animEpoch}-${bar.idx}`"
                    :opacity="activeIndex !== null && activeIndex !== bar.idx ? 0.45 : 1"
                    :style="barAnimStyle(bar.idx)"
                    class="voicett-anim-bar transition-opacity duration-150"
                >
                    <path
                        v-for="seg in bar.segments"
                        :key="seg.id"
                        :d="seg.path"
                        :fill="seg.color"
                        fill-opacity="0.92"
                    />
                    <circle
                        v-if="bar.hasError"
                        :cx="bar.barCenterX"
                        :cy="Math.max(marginTop + 3.5, bar.topY - 5.5)"
                        r="2.75"
                        fill="var(--chart-err)"
                        stroke="var(--chart-ring)"
                        stroke-width="1.25"
                    />
                </g>

                <!-- X-axis tick labels -->
                <text
                    v-for="idx in xTickValues"
                    :key="`x-${idx}`"
                    :x="xTickPos(idx)"
                    :y="svgHeight - 4"
                    :text-anchor="xTickAnchor(idx)"
                    class="fill-neutral-500 font-mono text-[11px] dark:fill-neutral-400"
                >
                    {{ labels[idx] ?? "" }}
                </text>
            </svg>

            <div
                v-if="activeSlot"
                :style="tooltipStyle"
                class="pointer-events-none absolute top-0 z-20 min-w-46 rounded-lg border border-neutral-200 bg-white/95 px-3 py-2 text-[12.5px]/5 shadow-md backdrop-blur-sm dark:border-neutral-800 dark:bg-neutral-950/95"
            >
                <p
                    class="mb-1.5 font-mono font-medium tabular-nums text-neutral-950 dark:text-white"
                >
                    {{ activeSlot.label }}
                </p>
                <p v-if="activeSlot.total <= 0" class="text-neutral-500 dark:text-neutral-400">
                    {{ activeSlot.emptyText }}
                </p>
                <div v-else class="space-y-1">
                    <div
                        class="mb-1 flex items-center justify-between gap-4 border-b border-neutral-100 pb-1 tabular-nums dark:border-neutral-900"
                    >
                        <span class="text-neutral-500 dark:text-neutral-400">Total</span>
                        <span class="font-mono font-semibold text-neutral-950 dark:text-white">
                            {{ formatPointValue(activeSlot.total, unit, valuePrefix) }}
                        </span>
                    </div>
                    <div
                        v-for="row in activeSlot.rows"
                        :key="row.id"
                        class="flex items-center justify-between gap-4 tabular-nums"
                    >
                        <span
                            class="inline-flex items-center gap-1.5 text-neutral-500 dark:text-neutral-400"
                        >
                            <span
                                class="size-1.5 shrink-0 rounded-full"
                                :style="{ backgroundColor: row.color }"
                                aria-hidden="true"
                            />
                            <span>{{ row.label }}</span>
                        </span>
                        <span class="inline-flex items-baseline gap-1.5 font-mono">
                            <span
                                class="font-medium"
                                :class="
                                    row.rawValue > 0
                                        ? 'text-neutral-950 dark:text-white'
                                        : 'text-neutral-500 dark:text-neutral-400'
                                "
                            >
                                {{ row.value }}
                            </span>
                            <span
                                v-if="showPercentInTooltip"
                                class="w-8 text-right text-[11px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                {{ row.pctLabel }}
                            </span>
                        </span>
                    </div>
                </div>
                <div
                    v-if="activeSlot.footnotes.length > 0"
                    class="mt-2 flex flex-wrap items-center gap-x-2.5 gap-y-0.5 border-t border-neutral-100 pt-1.5 font-mono text-[11.5px]/4 tabular-nums dark:border-neutral-900"
                >
                    <span
                        v-for="(note, nIdx) in activeSlot.footnotes"
                        :key="`fn-${nIdx}`"
                        :class="noteToneClass(note.tone)"
                    >
                        {{ note.label ? `${note.label} ${note.value}` : note.value }}
                    </span>
                </div>
            </div>

            <span class="sr-only" aria-live="polite">{{ srAnnouncement }}</span>
        </div>
    </section>
</template>
