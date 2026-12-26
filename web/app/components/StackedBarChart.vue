<script setup lang="ts">
import type { CSSProperties } from "vue";
import type { ChartKpiItem, ChartKpiTone, ChartTooltipNote } from "~~/shared/types/dashboard";
import {
    computeNiceMax,
    computeXTickValues,
    computeYAxisTicks,
    formatPointValue,
    formatYAxisTick,
} from "~~/shared/utils/chart-format";

export interface StackedBarSeries {
    id: string;
    label: string;
    color: string;
    values: number[];
}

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
        yAxisLabel?: string;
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
    }>(),
    {
        subtitle: undefined,
        tooltipLabels: undefined,
        unit: undefined,
        yAxisLabel: undefined,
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
    },
);

const slots = useSlots();
const hasControlsSlot = computed(() => Boolean(slots.controls));
const hasKpis = computed(() => (props.kpis?.length ?? 0) > 0);
const reservesKpiStrip = computed(() => hasKpis.value || props.expectedKpis > 0);
const showLegendInSubRow = computed(() => hasControlsSlot.value || reservesKpiStrip.value);
const canToggleLegend = computed(() => props.interactiveLegend && props.series.length > 1);

const hiddenSeriesIds = ref<ReadonlySet<string>>(new Set());
const isFiltered = computed(() => hiddenSeriesIds.value.size > 0);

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

const visibleSeries = computed<StackedBarSeries[]>(() => {
    if (hiddenSeriesIds.value.size === 0) {
        return props.series;
    }
    const filtered = props.series.filter((s) => !hiddenSeriesIds.value.has(s.id));
    return filtered.length > 0 ? filtered : props.series;
});

const seriesShares = computed<Map<string, number>>(() => {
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
    const shares = new Map<string, number>();
    for (const [id, sum] of totalsBySeries) {
        shares.set(id, grandTotal > 0 ? Math.round((sum / grandTotal) * 100) : 0);
    }
    return shares;
});

// Hide unfiltered error overlays when series are filtered so slot totals and badges stay consistent.
const hasAnyErrorSlot = computed(
    () =>
        !isFiltered.value &&
        Boolean(props.errorCounts?.some((n) => typeof n === "number" && n > 0)),
);

const chartWidth = computed(() => props.aspectWidth ?? 640);
const chartHeight = computed(() => props.height ?? 196);
const renderedSize = shallowRef<{ width: number; height: number } | null>(null);
const svgWidth = computed(() => renderedSize.value?.width ?? chartWidth.value);
const svgHeight = computed(() => renderedSize.value?.height ?? chartHeight.value);
const marginTop = 10;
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
        const len = formatYAxisTick(tick, yMax.value, { compact: true }).length;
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

const activeIndex = ref<number | null>(null);
const pinnedIndex = ref<number | null>(null);
const containerRef = ref<HTMLElement | null>(null);
const svgRef = ref<SVGSVGElement | null>(null);
let cachedRect: { left: number; width: number } | null = null;
let resizeObserver: ResizeObserver | null = null;

function syncRect(): { left: number; width: number } | null {
    const svg = svgRef.value;
    if (!svg) {
        cachedRect = null;
        return null;
    }
    const rect = svg.getBoundingClientRect();
    cachedRect = rect.width > 0 ? { left: rect.left, width: rect.width } : null;
    return cachedRect;
}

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

function resolveIndexFromClientX(clientX: number): number | null {
    const count = props.labels.length;
    if (count === 0) {
        return null;
    }
    const rect = cachedRect ?? syncRect();
    if (!rect || rect.width <= 0) {
        return null;
    }
    const svgX = ((clientX - rect.left) / rect.width) * svgWidth.value;
    if (svgX < marginLeft.value || svgX > svgWidth.value - marginRight) {
        return null;
    }
    const slotWidth = plotWidth.value / count;
    const idx = Math.floor((svgX - marginLeft.value) / slotWidth);
    return Math.min(count - 1, Math.max(0, idx));
}

function onPointerEnter(): void {
    syncRect();
}

function onPointerMove(event: PointerEvent): void {
    if (event.pointerType === "touch") {
        return;
    }
    activeIndex.value = resolveIndexFromClientX(event.clientX);
}

function onPointerLeave(): void {
    activeIndex.value = pinnedIndex.value;
    cachedRect = null;
}

function onClick(event: MouseEvent): void {
    const idx = resolveIndexFromClientX(event.clientX);
    if (idx === null) {
        pinnedIndex.value = null;
        activeIndex.value = null;
        return;
    }
    if (pinnedIndex.value === idx) {
        pinnedIndex.value = null;
        activeIndex.value = null;
    } else {
        pinnedIndex.value = idx;
        activeIndex.value = idx;
    }
}

function onKeyDown(event: KeyboardEvent): void {
    const count = props.labels.length;
    if (count === 0) {
        return;
    }
    const cur = activeIndex.value ?? count - 1;
    let next: number;
    if (event.key === "ArrowLeft") {
        next = Math.max(0, cur - 1);
    } else if (event.key === "ArrowRight") {
        next = Math.min(count - 1, cur + 1);
    } else if (event.key === "Home") {
        next = 0;
    } else if (event.key === "End") {
        next = count - 1;
    } else if (event.key === "Escape") {
        pinnedIndex.value = null;
        activeIndex.value = null;
        return;
    } else {
        return;
    }
    event.preventDefault();
    pinnedIndex.value = next;
    activeIndex.value = next;
}

function onBlur(): void {
    pinnedIndex.value = null;
    activeIndex.value = null;
}

function bindResizeObserver(): void {
    resizeObserver?.disconnect();
    resizeObserver = null;
    const el = containerRef.value;
    if (!el) {
        return;
    }
    updateRenderedSize(el);
    if (typeof ResizeObserver === "undefined") {
        return;
    }
    resizeObserver = new ResizeObserver(() => {
        cachedRect = null;
        updateRenderedSize(el);
    });
    resizeObserver.observe(el);
}

onMounted(() => {
    bindResizeObserver();
});

watch(containerRef, () => {
    cachedRect = null;
    bindResizeObserver();
});

watch(
    () => props.labels,
    () => {
        activeIndex.value = null;
        pinnedIndex.value = null;
        cachedRect = null;
    },
);

onBeforeUnmount(() => {
    resizeObserver?.disconnect();
    resizeObserver = null;
});

function noteToneClass(tone: ChartKpiTone | undefined): string {
    switch (tone) {
        case "error":
            return "font-medium text-rose-600 dark:text-rose-400";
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
        const pct = total > 0 ? Math.round((safeVal / total) * 100) : 0;
        return {
            id: s.id,
            label: s.label,
            color: s.color,
            rawValue: safeVal,
            pct,
            value: formatPointValue(safeVal, props.unit),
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
    const count = props.labels.length;
    if (idx === null || count === 0) {
        return {};
    }
    const xPct = (xTickPos(idx) / svgWidth.value) * 100;
    if (xPct > 58) {
        const rightPct = Math.min(78, Math.max(1, 100 - xPct + 2));
        return { right: `${rightPct.toFixed(1)}%` };
    }
    const leftPct = Math.min(68, Math.max(1, xPct + 2));
    return { left: `${leftPct.toFixed(1)}%` };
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
    return `${slot.label}: Total ${formatPointValue(slot.total, props.unit)} (${breakdown})`;
});
</script>

<template>
    <section
        class="rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div
            class="flex flex-wrap items-center justify-between gap-2"
            :class="reservesKpiStrip ? 'mb-3' : 'mb-4'"
        >
            <div class="flex flex-wrap items-baseline gap-2 whitespace-nowrap">
                <h2 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                    {{ title }}
                </h2>
                <span v-if="subtitle" class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                    {{ subtitle }}
                </span>
            </div>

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
                        <span
                            class="size-2.5 shrink-0 rounded-[2px]"
                            :class="hiddenSeriesIds.has(s.id) ? 'opacity-35' : ''"
                            :style="{ backgroundColor: s.color }"
                            aria-hidden="true"
                        />
                        <span class="text-trim">{{ s.label }}</span>
                        <span
                            v-if="showLegendShare"
                            class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
                        >
                            {{ seriesShares.get(s.id) ?? 0 }}%
                        </span>
                    </button>
                    <span
                        v-else
                        class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                    >
                        <span
                            class="size-2.5 shrink-0 rounded-[2px]"
                            :style="{ backgroundColor: s.color }"
                            aria-hidden="true"
                        />
                        <span class="text-trim">{{ s.label }}</span>
                        <span
                            v-if="showLegendShare"
                            class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
                        >
                            {{ seriesShares.get(s.id) ?? 0 }}%
                        </span>
                    </span>
                </template>

                <span
                    v-if="hasAnyErrorSlot"
                    class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                >
                    <span
                        class="size-1.5 shrink-0 rounded-full"
                        style="background-color: var(--chart-err)"
                        aria-hidden="true"
                    />
                    <span class="text-trim">Error slot</span>
                </span>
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
            class="mb-2.5 flex flex-wrap items-center gap-x-3.5 gap-y-1 text-[12px]/4"
        >
            <template v-for="s in series" :key="`sub-${s.id}`">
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
                    <span
                        class="size-2.5 shrink-0 rounded-[2px]"
                        :class="hiddenSeriesIds.has(s.id) ? 'opacity-35' : ''"
                        :style="{ backgroundColor: s.color }"
                        aria-hidden="true"
                    />
                    <span class="text-trim">{{ s.label }}</span>
                    <span
                        v-if="showLegendShare"
                        class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
                    >
                        {{ seriesShares.get(s.id) ?? 0 }}%
                    </span>
                </button>
                <span
                    v-else
                    class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                >
                    <span
                        class="size-2.5 shrink-0 rounded-[2px]"
                        :style="{ backgroundColor: s.color }"
                        aria-hidden="true"
                    />
                    <span class="text-trim">{{ s.label }}</span>
                    <span
                        v-if="showLegendShare"
                        class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
                    >
                        {{ seriesShares.get(s.id) ?? 0 }}%
                    </span>
                </span>
            </template>

            <span
                v-if="hasAnyErrorSlot"
                class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
            >
                <span
                    class="size-1.5 shrink-0 rounded-full"
                    style="background-color: var(--chart-err)"
                    aria-hidden="true"
                />
                <span class="text-trim">Error slot</span>
            </span>
        </div>

        <div
            v-if="yAxisLabel && (loading || labels.length > 0)"
            class="mb-0.5 flex items-center justify-between"
            :class="loading && labels.length === 0 ? 'opacity-0' : ''"
            :aria-hidden="loading && labels.length === 0 ? 'true' : undefined"
        >
            <span
                class="text-micro text-trim whitespace-nowrap text-neutral-500 dark:text-neutral-400"
            >
                {{ yAxisLabel }}
            </span>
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
                        class="fill-neutral-500 text-[12px] dark:fill-neutral-400"
                    >
                        {{ formatYAxisTick(tick, yMax, { compact: true }) }}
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
                    :key="`bar-${bar.idx}`"
                    :opacity="activeIndex !== null && activeIndex !== bar.idx ? 0.45 : 1"
                    class="transition-opacity duration-150"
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
                    class="fill-neutral-500 text-[12px] dark:fill-neutral-400"
                >
                    {{ labels[idx] ?? "" }}
                </text>
            </svg>

            <div
                v-if="activeSlot"
                :style="tooltipStyle"
                class="pointer-events-none absolute top-0 z-20 min-w-46 rounded-lg border border-neutral-200 bg-white/95 px-3 py-2 text-[13px]/5 shadow-md backdrop-blur-sm dark:border-neutral-800 dark:bg-neutral-950/95"
            >
                <p class="mb-1.5 font-medium tabular-nums text-neutral-950 dark:text-white">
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
                        <span class="font-semibold text-neutral-950 dark:text-white">
                            {{ formatPointValue(activeSlot.total, unit) }}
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
                        <span class="inline-flex items-baseline gap-1.5">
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
                                class="w-7 text-right text-[11px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                {{ row.pct }}%
                            </span>
                        </span>
                    </div>
                </div>
                <div
                    v-if="activeSlot.footnotes.length > 0"
                    class="mt-2 flex flex-wrap items-center gap-x-2.5 gap-y-0.5 border-t border-neutral-100 pt-1.5 text-[12px]/4 tabular-nums dark:border-neutral-900"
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
