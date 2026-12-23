<script setup lang="ts">
import {
    type ChartCurve,
    type ChartLinearGradient,
    type ChartPoint,
    areaY,
    defineChart,
    lineY,
} from "@tanstack/charts";
import { crosshair } from "@tanstack/charts/crosshair";
import { decorative } from "@tanstack/charts/mark/decorative";
import { scaleLinear } from "@tanstack/charts/scales/linear";
import { scaleOrdinal } from "@tanstack/charts/scales/ordinal";
import { computed, useId } from "vue";
import { buildMonotonePath } from "~~/shared/utils/spline";

export interface ChartSeries {
    id: string;
    label: string;
    color: string;
    values: number[];
    fill?: boolean;
    dashed?: boolean;
}

interface PlotRow {
    idx: number;
    seriesId: string;
    value: number;
}

const props = defineProps<{
    title: string;
    labels: string[];
    series: ChartSeries[];
    unit?: string;
    height?: number;
    loading?: boolean;
}>();

const chartUid = useId().replace(/[^a-zA-Z0-9_-]/g, "");
const chartHeight = computed(() => props.height ?? 196);
const aspectRatio = computed(() => 640 / chartHeight.value);

const monotoneCurve: ChartCurve = {
    line: (points) => buildMonotonePath(points.map(([x, y]) => ({ x, y }))),
    area: (top, bottom) => {
        if (top.length === 0 || bottom.length === 0) {
            return "";
        }
        const topPath = buildMonotonePath(top.map(([x, y]) => ({ x, y })));
        const firstBottom = bottom[0];
        const lastBottom = bottom[bottom.length - 1];
        if (!firstBottom || !lastBottom) {
            return "";
        }
        return `${topPath} L${lastBottom[0].toFixed(1)},${lastBottom[1].toFixed(1)} L${firstBottom[0].toFixed(1)},${firstBottom[1].toFixed(1)} Z`;
    },
};

const maxValue = computed(() => {
    let max = 0;
    for (const s of props.series) {
        for (const v of s.values) {
            if (Number.isFinite(v) && v > max) {
                max = v;
            }
        }
    }
    if (max <= 0) {
        return 1;
    }
    const rawStep = (max * 1.1) / 4;
    const mag = 10 ** Math.floor(Math.log10(rawStep));
    const norm = rawStep / mag;
    const niceNorm = norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 2.5 ? 2.5 : norm <= 5 ? 5 : 10;
    return niceNorm * mag * 4;
});

const xTickValues = computed<number[]>(() => {
    const count = props.labels.length;
    if (count === 0) {
        return [];
    }
    if (count <= 5) {
        return Array.from({ length: count }, (_, i) => i);
    }
    const step = Math.ceil((count - 1) / 4);
    const out: number[] = [];
    for (let i = 0; i < count; i += step) {
        out.push(i);
    }
    if (out[out.length - 1] !== count - 1) {
        out.push(count - 1);
    }
    return out;
});

function formatYAxisTick(val: number): string {
    const maxVal = maxValue.value;
    if (!Number.isFinite(val) || val === 0) {
        return "0";
    }
    if (maxVal >= 10) {
        return Math.round(val).toString();
    }
    if (maxVal >= 1) {
        return val.toFixed(1);
    }
    if (maxVal >= 0.05) {
        return val.toFixed(2);
    }
    if (maxVal >= 0.005) {
        return val.toFixed(3);
    }
    return val.toFixed(4);
}

function formatPointValue(v: number): string {
    if (!Number.isFinite(v)) {
        return "0";
    }
    const formatted = Number.isInteger(v)
        ? String(v)
        : v >= 10
          ? v.toFixed(1)
          : v >= 0.05
            ? v.toFixed(2)
            : v >= 0.005
              ? v.toFixed(3)
              : v.toFixed(4);
    return props.unit ? `${formatted} ${props.unit}` : formatted;
}

function areaTopOpacity(series: ChartSeries, index: number): number {
    if (props.series.length === 1) {
        return 0.18;
    }
    if (series.dashed) {
        return 0.06;
    }
    return index === 0 ? 0.15 : 0.09;
}

const seriesById = computed(() => {
    const map = new Map<string, { item: ChartSeries; order: number }>();
    props.series.forEach((item, order) => {
        map.set(item.id, { item, order });
    });
    return map;
});

const chartDefinition = computed(() => {
    const count = props.labels.length;
    const xMax = Math.max(1, count - 1);
    const yMax = maxValue.value;
    const seriesIds = props.series.map((s) => s.id);
    const seriesColors = props.series.map((s) => s.color);

    const gradients: ChartLinearGradient[] = props.series.map((s, idx) => ({
        id: `area-${chartUid}-${idx}`,
        x1: 0,
        y1: 0,
        x2: 0,
        y2: 1,
        stops: [
            { offset: 0, color: s.color, opacity: areaTopOpacity(s, idx) },
            { offset: 1, color: s.color, opacity: 0.01 },
        ],
    }));

    const marks = [
        ...props.series.flatMap((s, idx) => {
            const rows: PlotRow[] = props.labels.map((_, i) => ({
                idx: i,
                seriesId: s.id,
                value: Number.isFinite(s.values[i]) ? Math.max(0, s.values[i] ?? 0) : 0,
            }));
            const gradId = gradients[idx]?.id ?? `area-${chartUid}-${idx}`;
            return [
                decorative(
                    areaY(rows, {
                        x: "idx",
                        y1: 0,
                        y2: "value",
                        z: "seriesId",
                        color: "seriesId",
                        curve: monotoneCurve,
                        fill: `url(#${gradId})`,
                        fillOpacity: 1,
                    }),
                ),
                lineY(rows, {
                    id: s.id,
                    x: "idx",
                    y: "value",
                    z: "seriesId",
                    color: "seriesId",
                    curve: monotoneCurve,
                    strokeWidth: 1.75,
                    strokeDasharray: s.dashed ? "4 3" : undefined,
                    lineCap: "round",
                    lineJoin: "round",
                }),
            ];
        }),
        crosshair({
            x: {
                stroke: "var(--ui-border-accented)",
                strokeDasharray: "3 3",
                strokeWidth: 1,
            },
            y: false,
            marker: {
                radius: 3.5,
                stroke: "var(--chart-ring)",
                strokeWidth: 1.5,
            },
        }),
    ];

    return defineChart({
        marks,
        scales: {
            x: {
                scale: scaleLinear().domain([0, xMax]),
                axis: {
                    line: { stroke: "var(--ui-border)", strokeWidth: 1 },
                    ticks: {
                        values: xTickValues.value,
                        line: false,
                        padding: 8,
                        format: (v: number) => props.labels[Math.round(v)] ?? "",
                    },
                    tickLabels: {
                        fontSize: 12,
                        thin: { minGap: 32, priority: "ends" },
                    },
                },
            },
            y: {
                scale: scaleLinear().domain([0, yMax]),
                grid: {
                    stroke: "var(--ui-border)",
                    strokeOpacity: 0.55,
                    strokeWidth: 1,
                },
                axis: {
                    line: false,
                    ticks: {
                        values: [0, yMax * 0.25, yMax * 0.5, yMax * 0.75, yMax],
                        line: false,
                        padding: 8,
                        format: formatYAxisTick,
                    },
                    tickLabels: {
                        fontSize: 12,
                    },
                },
            },
        },
        color: {
            scale: scaleOrdinal().domain(seriesIds).range(seriesColors),
        },
        gradients,
        theme: {
            foreground: "var(--ui-text)",
            muted: "var(--ui-text-muted)",
            grid: "var(--ui-border)",
            background: "var(--chart-ring)",
            palette: seriesColors,
            focusRing: false,
        },
        margin: { top: 10, right: 20, bottom: 24 },
        svgAnimation: false,
        focus: "group-x",
        maxFocusDistance: Number.POSITIVE_INFINITY,
    });
});

interface TooltipRowDisplay {
    id: string;
    label: string;
    color: string;
    value: string;
}

function buildTooltipDisplay(
    points: readonly ChartPoint<unknown>[],
): { title: string; rows: TooltipRowDisplay[] } {
    const first = points[0];
    const xIdx = typeof first?.xValue === "number" ? Math.round(first.xValue) : -1;
    const title = xIdx >= 0 ? (props.labels[xIdx] ?? "") : "";

    const bySeries = new Map<string, number>();
    for (const pt of points) {
        const datum = pt.datum as Partial<PlotRow> | null;
        if (datum && typeof datum.seriesId === "string" && typeof datum.value === "number") {
            bySeries.set(datum.seriesId, datum.value);
        }
    }

    const rows: TooltipRowDisplay[] = [];
    for (const [id, entry] of seriesById.value) {
        const value = bySeries.get(id);
        if (value !== undefined) {
            rows.push({
                id,
                label: entry.item.label,
                color: entry.item.color,
                value: formatPointValue(value),
            });
        }
    }
    return { title, rows };
}
</script>

<template>
    <section
        class="rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex flex-wrap items-baseline justify-between gap-2">
            <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                {{ title }}
            </h2>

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
            </div>
        </div>

        <div
            v-if="loading && labels.length === 0"
            :style="{ aspectRatio: `640 / ${chartHeight}` }"
            class="flex w-full items-end px-2 pb-4 pt-2"
            aria-hidden="true"
        >
            <USkeleton class="h-full w-full rounded-lg" />
        </div>

        <div
            v-else-if="labels.length === 0"
            :style="{ aspectRatio: `640 / ${chartHeight}` }"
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

        <UChart
            v-else
            :definition="chartDefinition"
            :aspect-ratio="aspectRatio"
            :aria-label="title"
            :tooltip="{
                portal: false,
                content: { side: 'top', sideOffset: 10, updatePositionStrategy: 'always' },
            }"
            :ui="{
                root: 'select-none tabular-nums',
                tooltip:
                    'min-w-[152px] rounded-lg border border-neutral-200 bg-white/95 px-3 py-2 text-[13px] shadow-sm backdrop-blur-sm ring-0 dark:border-neutral-800 dark:bg-neutral-950/95',
            }"
        >
            <template #tooltip="{ points }">
                <template v-for="tip in [buildTooltipDisplay(points)]" :key="tip.title">
                    <p
                        v-if="tip.title"
                        class="mb-1.5 font-medium tabular-nums text-neutral-950 dark:text-white"
                    >
                        {{ tip.title }}
                    </p>
                    <div class="space-y-1">
                        <div
                            v-for="row in tip.rows"
                            :key="row.id"
                            class="flex items-center justify-between gap-4 tabular-nums"
                        >
                            <span
                                class="inline-flex items-center gap-1.5 text-neutral-500 dark:text-neutral-400"
                            >
                                <span
                                    class="h-1.5 w-1.5 shrink-0 rounded-full"
                                    :style="{ backgroundColor: row.color }"
                                />
                                <span>{{ row.label }}</span>
                            </span>
                            <span class="font-medium text-neutral-950 dark:text-white">
                                {{ row.value }}
                            </span>
                        </div>
                    </div>
                </template>
            </template>
        </UChart>
    </section>
</template>
