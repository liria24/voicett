<script setup lang="ts">
import type { CSSProperties } from "vue";
import type { AdminDailyActivityResponse, DailyActivityItem } from "~~/shared/types/voicett";
import {
    formatAudioMs,
    formatCalendarDayUtc,
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatShortMonthUtc,
} from "~~/shared/utils/format";

const props = defineProps<{
    activity: AdminDailyActivityResponse | null;
    loading?: boolean;
}>();

interface HeatmapCell {
    day: string;
    col: number;
    row: number;
    level: 0 | 1 | 2 | 3 | 4;
    requests: number;
    cacheHits: number;
    errors: number;
    audioMsSum: number;
    activeVcSeconds: number;
    activeGuilds: number;
    inFuture: boolean;
}

const cellSize = 13;
const cellGap = 3;
const step = cellSize + cellGap;
const leftPad = 32;
const topPad = 20;

const hoveredCell = ref<HeatmapCell | null>(null);
const pinnedCell = ref<HeatmapCell | null>(null);
const scrollContainer = ref<HTMLDivElement | null>(null);
const svgRef = ref<SVGSVGElement | null>(null);
const scrollLeftPx = ref(0);
const containerWidthPx = ref(0);
const svgRenderedWidthPx = ref(0);

interface CachedRect {
    left: number;
    top: number;
    width: number;
    height: number;
}

let cachedSvgRect: CachedRect | null = null;
let resizeObserver: ResizeObserver | null = null;

function syncScrollMetrics(): void {
    const el = scrollContainer.value;
    if (!el) {
        return;
    }
    scrollLeftPx.value = el.scrollLeft;
    containerWidthPx.value = el.clientWidth;
}

function syncSvgRect(): CachedRect | null {
    const svg = svgRef.value;
    if (!svg) {
        cachedSvgRect = null;
        return null;
    }
    const rect = svg.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) {
        cachedSvgRect = null;
        return null;
    }
    cachedSvgRect = {
        left: rect.left,
        top: rect.top,
        width: rect.width,
        height: rect.height,
    };
    svgRenderedWidthPx.value = rect.width;
    return cachedSvgRect;
}

function onContainerScroll(): void {
    syncScrollMetrics();
    // Horizontal scroll shifts SVG viewport left coordinate; invalidate cached rect so next move refreshes once.
    cachedSvgRect = null;
}

function scrollToLatest(): void {
    const el = scrollContainer.value;
    if (el && el.scrollWidth > el.clientWidth) {
        el.scrollLeft = el.scrollWidth;
    }
    syncScrollMetrics();
    syncSvgRect();
}

function bindResizeObserver(): void {
    resizeObserver?.disconnect();
    resizeObserver = null;
    if (typeof ResizeObserver === "undefined") {
        return;
    }
    const container = scrollContainer.value;
    const svg = svgRef.value;
    if (!container && !svg) {
        return;
    }
    resizeObserver = new ResizeObserver(() => {
        cachedSvgRect = null;
        syncScrollMetrics();
        syncSvgRect();
    });
    if (container) {
        resizeObserver.observe(container);
    }
    if (svg) {
        resizeObserver.observe(svg);
    }
}

onMounted(() => {
    void nextTick(() => {
        scrollToLatest();
        bindResizeObserver();
    });
});

watch([scrollContainer, svgRef], () => {
    cachedSvgRect = null;
    bindResizeObserver();
});

onBeforeUnmount(() => {
    resizeObserver?.disconnect();
    resizeObserver = null;
});

watch(
    () => props.activity,
    () => {
        hoveredCell.value = null;
        pinnedCell.value = null;
        cachedSvgRect = null;
        void nextTick(scrollToLatest);
    },
);

function isoDayUtc(d: Date): string {
    return d.toISOString().slice(0, 10);
}

function intensityLevel(requests: number, maxRequests: number): 0 | 1 | 2 | 3 | 4 {
    if (requests <= 0) {
        return 0;
    }
    if (maxRequests <= 4) {
        return Math.min(4, Math.max(1, requests)) as 1 | 2 | 3 | 4;
    }
    const ratio = Math.sqrt(requests / maxRequests);
    if (ratio <= 0.28) {
        return 1;
    }
    if (ratio <= 0.54) {
        return 2;
    }
    if (ratio <= 0.78) {
        return 3;
    }
    return 4;
}

function resolveReferenceDateUtc(activity: AdminDailyActivityResponse | null): Date | null {
    if (!activity) {
        return null;
    }
    if (activity.timestamp) {
        const parsed = new Date(activity.timestamp);
        if (!Number.isNaN(parsed.getTime())) {
            return new Date(
                Date.UTC(parsed.getUTCFullYear(), parsed.getUTCMonth(), parsed.getUTCDate()),
            );
        }
    }
    let latestDayMs = Number.NaN;
    for (const item of activity.items) {
        const ms = Date.parse(`${item.day}T00:00:00Z`);
        if (Number.isFinite(ms) && (!Number.isFinite(latestDayMs) || ms > latestDayMs)) {
            latestDayMs = ms;
        }
    }
    return Number.isFinite(latestDayMs) ? new Date(latestDayMs) : null;
}

const totalDays = computed(() => {
    const raw = props.activity?.days;
    if (typeof raw !== "number" || !Number.isFinite(raw) || raw <= 0) {
        return 365;
    }
    return Math.min(365, Math.max(1, Math.round(raw)));
});

const windowLabel = computed(() => {
    const days = totalDays.value;
    if (days >= 364) {
        return "Past 52 weeks (UTC)";
    }
    return `Past ${days} ${days === 1 ? "day" : "days"} (UTC)`;
});

const calendarData = computed(() => {
    const itemsMap = new Map<string, DailyActivityItem>();
    for (const item of props.activity?.items ?? []) {
        itemsMap.set(item.day, item);
    }

    const todayUtc = resolveReferenceDateUtc(props.activity);
    if (!todayUtc) {
        return {
            weeks: 0,
            cells: [] as HeatmapCell[],
            cellLookup: new Map<string, HeatmapCell>(),
            monthLabels: [] as Array<{ col: number; label: string }>,
        };
    }
    const todayMs = todayUtc.getTime();
    const spanDays = totalDays.value;

    const rawStart = new Date(todayUtc);
    rawStart.setUTCDate(rawStart.getUTCDate() - (spanDays - 1));
    // Align first column to Sunday so every column is a clean Sun-Sat week.
    const startUtc = new Date(rawStart);
    startUtc.setUTCDate(startUtc.getUTCDate() - startUtc.getUTCDay());

    const endUtc = new Date(todayUtc);
    endUtc.setUTCDate(endUtc.getUTCDate() + (6 - endUtc.getUTCDay()));

    const maxRequests = props.activity?.max_requests ?? 0;
    const cells: HeatmapCell[] = [];
    const cellLookup = new Map<string, HeatmapCell>();
    const monthLabels: Array<{ col: number; label: string }> = [];

    const cursor = new Date(startUtc);
    let col = 0;
    let lastMonth = -1;
    let lastMonthCol = -4;

    while (cursor.getTime() <= endUtc.getTime()) {
        for (let row = 0; row < 7; row++) {
            const d = new Date(cursor);
            const dayStr = isoDayUtc(d);
            const inFuture = d.getTime() > todayMs;
            const month = d.getUTCMonth();

            if (row === 0 && !inFuture && month !== lastMonth) {
                if (col - lastMonthCol >= 3) {
                    monthLabels.push({
                        col,
                        label: formatShortMonthUtc(dayStr),
                    });
                    lastMonthCol = col;
                }
                lastMonth = month;
            }

            const rec = itemsMap.get(dayStr);
            const requests = rec?.requests ?? 0;
            const cell: HeatmapCell = {
                day: dayStr,
                col,
                row,
                level: inFuture ? 0 : intensityLevel(requests, maxRequests),
                requests,
                cacheHits: rec?.cache_hits ?? 0,
                errors: rec?.errors ?? 0,
                audioMsSum: rec?.audio_ms_sum ?? 0,
                activeVcSeconds: rec?.active_vc_seconds ?? 0,
                activeGuilds: rec?.active_guilds ?? 0,
                inFuture,
            };
            cells.push(cell);
            if (!inFuture) {
                cellLookup.set(`${col}:${row}`, cell);
            }
            cursor.setUTCDate(cursor.getUTCDate() + 1);
        }
        col++;
    }

    return {
        weeks: col,
        cells,
        cellLookup,
        monthLabels,
    };
});

const svgWidth = computed(() => leftPad + calendarData.value.weeks * step);
const svgHeight = topPad + 7 * step;

function cellFill(level: 0 | 1 | 2 | 3 | 4): string {
    return `var(--heat-${level})`;
}

function onSvgPointerEnter(): void {
    syncScrollMetrics();
    syncSvgRect();
}

function onSvgPointerLeave(): void {
    hoveredCell.value = pinnedCell.value;
    cachedSvgRect = null;
}

function resolveCellFromPointer(clientX: number, clientY: number): HeatmapCell | null {
    const rect = cachedSvgRect ?? syncSvgRect();
    if (!rect || rect.width <= 0 || rect.height <= 0) {
        return null;
    }
    const svgX = ((clientX - rect.left) / rect.width) * svgWidth.value;
    const svgY = ((clientY - rect.top) / rect.height) * svgHeight;
    const col = Math.floor((svgX - leftPad) / step);
    const row = Math.floor((svgY - topPad) / step);
    const localX = svgX - leftPad - col * step;
    const localY = svgY - topPad - row * step;

    if (
        col < 0 ||
        row < 0 ||
        row >= 7 ||
        localX < 0 ||
        localX > cellSize ||
        localY < 0 ||
        localY > cellSize
    ) {
        return null;
    }
    return calendarData.value.cellLookup.get(`${col}:${row}`) ?? null;
}

function onSvgPointerMove(event: PointerEvent): void {
    if (event.pointerType === "touch") {
        return;
    }
    const match = resolveCellFromPointer(event.clientX, event.clientY);
    if (hoveredCell.value?.day !== match?.day) {
        hoveredCell.value = match;
    }
}

function onSvgClick(event: MouseEvent): void {
    syncScrollMetrics();
    syncSvgRect();
    const match = resolveCellFromPointer(event.clientX, event.clientY);
    if (!match || pinnedCell.value?.day === match.day) {
        pinnedCell.value = null;
        hoveredCell.value = null;
        return;
    }
    pinnedCell.value = match;
    hoveredCell.value = match;
}

function findLastValidCell(): HeatmapCell | null {
    const cells = calendarData.value.cells;
    for (let i = cells.length - 1; i >= 0; i--) {
        const c = cells[i];
        if (c && !c.inFuture) {
            return c;
        }
    }
    return null;
}

function findFirstValidCell(): HeatmapCell | null {
    const cells = calendarData.value.cells;
    for (let i = 0; i < cells.length; i++) {
        const c = cells[i];
        if (c && !c.inFuture) {
            return c;
        }
    }
    return null;
}

function onSvgKeyDown(event: KeyboardEvent): void {
    const cur = hoveredCell.value ?? findLastValidCell();
    if (!cur) {
        return;
    }
    let next: HeatmapCell | null;
    if (event.key === "Escape") {
        pinnedCell.value = null;
        hoveredCell.value = null;
        return;
    }
    if (event.key === "Home") {
        next = findFirstValidCell();
    } else if (event.key === "End") {
        next = findLastValidCell();
    } else if (
        event.key === "ArrowLeft" ||
        event.key === "ArrowRight" ||
        event.key === "ArrowUp" ||
        event.key === "ArrowDown"
    ) {
        const deltaCol = event.key === "ArrowLeft" ? -1 : event.key === "ArrowRight" ? 1 : 0;
        const deltaRow = event.key === "ArrowUp" ? -1 : event.key === "ArrowDown" ? 1 : 0;
        let nextCol = cur.col + deltaCol;
        let nextRow = cur.row + deltaRow;
        if (nextRow < 0) {
            nextRow = 6;
            nextCol -= 1;
        } else if (nextRow > 6) {
            nextRow = 0;
            nextCol += 1;
        }
        next = calendarData.value.cellLookup.get(`${nextCol}:${nextRow}`) ?? cur;
    } else {
        return;
    }
    event.preventDefault();
    const el = scrollContainer.value;
    if (el && next && svgWidth.value > 0 && el.scrollWidth > el.clientWidth) {
        const renderedWidth = svgRenderedWidthPx.value || el.scrollWidth;
        const cellLeftPx = ((leftPad + next.col * step) / svgWidth.value) * renderedWidth;
        const cellRightPx =
            ((leftPad + next.col * step + cellSize) / svgWidth.value) * renderedWidth;
        const padPx = 24;
        if (cellLeftPx < el.scrollLeft + padPx) {
            el.scrollLeft = Math.max(0, cellLeftPx - padPx);
        } else if (cellRightPx > el.scrollLeft + el.clientWidth - padPx) {
            el.scrollLeft = Math.min(
                el.scrollWidth - el.clientWidth,
                cellRightPx - el.clientWidth + padPx,
            );
        }
    }
    syncScrollMetrics();
    syncSvgRect();
    pinnedCell.value = next;
    hoveredCell.value = next;
}

function onSvgBlur(): void {
    pinnedCell.value = null;
    hoveredCell.value = null;
}

const tooltipStyle = computed<CSSProperties>(() => {
    const cell = hoveredCell.value;
    if (!cell || svgWidth.value <= 0) {
        return {};
    }
    const renderedSvgWidth = svgRenderedWidthPx.value;
    const visibleWidth = containerWidthPx.value || renderedSvgWidth;
    if (renderedSvgWidth > 0 && visibleWidth > 0) {
        const cellCenterPx =
            ((leftPad + cell.col * step + cellSize / 2) / svgWidth.value) * renderedSvgWidth -
            scrollLeftPx.value;
        const xPct = Math.max(0, Math.min(100, (cellCenterPx / visibleWidth) * 100));
        if (xPct > 60) {
            const rightPct = Math.min(82, Math.max(1, 100 - xPct + 1.5));
            return { right: `${rightPct.toFixed(1)}%` };
        }
        const leftPct = Math.min(70, Math.max(1, xPct + 1.5));
        return { left: `${leftPct.toFixed(1)}%` };
    }
    const fallbackPct = ((leftPad + cell.col * step + cellSize / 2) / svgWidth.value) * 100;
    return fallbackPct > 60
        ? { right: `${Math.min(82, Math.max(1, 100 - fallbackPct + 1.5)).toFixed(1)}%` }
        : { left: `${Math.min(70, Math.max(1, fallbackPct + 1.5)).toFixed(1)}%` };
});

const summaryLabel = computed(() => {
    if (!props.activity) {
        return "";
    }
    const reqs = formatNumber(props.activity.total_requests);
    const active = formatNumber(props.activity.active_days);
    return `${reqs} requests · ${active} active days`;
});

const hoveredCellDetail = computed(() => {
    const cell = hoveredCell.value;
    if (!cell) {
        return "";
    }
    const parts: string[] = [];
    if (cell.activeGuilds > 0) {
        parts.push(`${cell.activeGuilds} ${cell.activeGuilds === 1 ? "guild" : "guilds"}`);
    }
    if (cell.audioMsSum > 0) {
        parts.push(`${formatAudioMs(cell.audioMsSum)} audio`);
    } else if (cell.activeVcSeconds > 0) {
        parts.push(`${formatDurationSeconds(cell.activeVcSeconds)} VC`);
    }
    if (cell.requests > 0) {
        parts.push(`${formatPercent(cell.cacheHits / cell.requests, 0)} cache`);
    }
    return parts.join(" · ");
});

const srAnnouncement = computed(() => {
    const cell = hoveredCell.value;
    if (!cell) {
        return "";
    }
    const reqText =
        cell.requests > 0
            ? `${formatNumber(cell.requests)} ${cell.requests === 1 ? "request" : "requests"}`
            : "No requests";
    return hoveredCellDetail.value
        ? `${formatCalendarDayUtc(cell.day)}: ${reqText} (${hoveredCellDetail.value})`
        : `${formatCalendarDayUtc(cell.day)}: ${reqText}`;
});

const weekdayLabels: Array<{ row: number; label: string }> = [
    { row: 1, label: "Mon" },
    { row: 3, label: "Wed" },
    { row: 5, label: "Fri" },
];

const legendLevels: Array<0 | 1 | 2 | 3 | 4> = [0, 1, 2, 3, 4];
</script>

<template>
    <section
        class="rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex flex-wrap items-baseline justify-between gap-2">
            <h2
                class="whitespace-nowrap text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
            >
                Daily activity
            </h2>
            <span
                v-if="summaryLabel"
                class="text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
            >
                {{ summaryLabel }}
            </span>
        </div>

        <div v-if="loading && !activity" aria-hidden="true">
            <USkeleton
                class="w-full rounded-lg"
                style="aspect-ratio: 880 / 132; min-height: 112px"
            />
            <div
                class="mt-2.5 flex items-center justify-between text-[13px] text-neutral-500 dark:text-neutral-400"
            >
                <span>{{ windowLabel }}</span>
                <span class="opacity-0">Less More</span>
            </div>
        </div>

        <AdminEmptyState
            v-else-if="!activity || calendarData.weeks === 0"
            description="No daily activity data."
            padding-class="py-10"
        />

        <div v-else class="relative" @pointerleave="onSvgPointerLeave">
            <div
                ref="scrollContainer"
                class="overflow-x-auto pb-1"
                @scroll.passive="onContainerScroll"
            >
                <svg
                    ref="svgRef"
                    :viewBox="`0 0 ${svgWidth} ${svgHeight}`"
                    tabindex="0"
                    class="block h-auto w-full min-w-175 cursor-pointer select-none rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                    role="img"
                    aria-label="Daily usage contribution heatmap. Use arrow keys or tap a day to inspect activity."
                    @pointerenter="onSvgPointerEnter"
                    @pointermove="onSvgPointerMove"
                    @click="onSvgClick"
                    @keydown="onSvgKeyDown"
                    @blur="onSvgBlur"
                >
                    <g v-memo="[calendarData]">
                        <text
                            v-for="m in calendarData.monthLabels"
                            :key="`m-${m.col}-${m.label}`"
                            :x="leftPad + m.col * step"
                            :y="12"
                            class="fill-neutral-500 text-[12px] dark:fill-neutral-400"
                        >
                            {{ m.label }}
                        </text>

                        <text
                            v-for="wd in weekdayLabels"
                            :key="wd.label"
                            x="0"
                            :y="topPad + wd.row * step + 10"
                            class="fill-neutral-500 text-[12px] dark:fill-neutral-400"
                        >
                            {{ wd.label }}
                        </text>

                        <template v-for="cell in calendarData.cells" :key="cell.day">
                            <rect
                                v-if="!cell.inFuture"
                                :x="leftPad + cell.col * step"
                                :y="topPad + cell.row * step"
                                :width="cellSize"
                                :height="cellSize"
                                rx="2.5"
                                ry="2.5"
                                :fill="cellFill(cell.level)"
                                :stroke="cell.level === 0 ? 'var(--heat-0-stroke)' : 'none'"
                                stroke-width="1"
                                class="cursor-default"
                            />
                        </template>
                    </g>

                    <rect
                        v-if="hoveredCell"
                        :x="leftPad + hoveredCell.col * step"
                        :y="topPad + hoveredCell.row * step"
                        :width="cellSize"
                        :height="cellSize"
                        rx="2.5"
                        ry="2.5"
                        fill="none"
                        stroke="var(--ui-text)"
                        stroke-width="1.25"
                        class="pointer-events-none"
                    />
                </svg>
            </div>

            <div
                v-if="hoveredCell"
                :style="tooltipStyle"
                class="pointer-events-none absolute bottom-[calc(100%+8px)] z-20 min-w-43 rounded-lg border border-neutral-200 bg-white/95 px-3 py-2 text-[13px]/5 shadow-md backdrop-blur-sm dark:border-neutral-800 dark:bg-neutral-950/95"
            >
                <p class="font-medium tabular-nums text-neutral-950 dark:text-white">
                    {{ formatCalendarDayUtc(hoveredCell.day) }}
                </p>
                <p class="mt-0.5 tabular-nums text-neutral-700 dark:text-neutral-200">
                    {{
                        hoveredCell.requests > 0
                            ? `${formatNumber(hoveredCell.requests)} ${hoveredCell.requests === 1 ? "request" : "requests"}`
                            : "No requests"
                    }}
                </p>
                <p
                    v-if="hoveredCellDetail"
                    class="mt-0.5 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    {{ hoveredCellDetail }}
                </p>
            </div>

            <div
                class="mt-3 flex flex-wrap items-center justify-between gap-2 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
            >
                <span class="text-trim">{{ windowLabel }}</span>

                <div class="inline-flex items-center gap-1.5">
                    <span class="text-trim">Less</span>
                    <svg width="74" height="12" viewBox="0 0 74 12" aria-hidden="true">
                        <rect
                            v-for="(lvl, idx) in legendLevels"
                            :key="lvl"
                            :x="idx * 15 + 1"
                            y="1"
                            width="10"
                            height="10"
                            rx="2"
                            ry="2"
                            :fill="cellFill(lvl)"
                            :stroke="lvl === 0 ? 'var(--heat-0-stroke)' : 'none'"
                            stroke-width="1"
                        />
                    </svg>
                    <span class="text-trim">More</span>
                </div>
            </div>
            <span class="sr-only" aria-live="polite">{{ srAnnouncement }}</span>
        </div>
    </section>
</template>
