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
import { dot } from "@tanstack/charts/dot";
import { decorative } from "@tanstack/charts/mark/decorative";
import { ruleX } from "@tanstack/charts/rule";
import { scaleLinear } from "@tanstack/charts/scales/linear";
import { scaleOrdinal } from "@tanstack/charts/scales/ordinal";
import { computed, useId } from "vue";
import { buildMonotonePath } from "~~/shared/utils/spline";
import type { ChartSeries, ChartVerticalMarker } from "./LineChart.vue";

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
    rightUnit?: string;
    markers?: ChartVerticalMarker[];
    aspectRatio: number;
}>();

const chartUid = useId().replace(/[^a-zA-Z0-9_-]/g, "");

const monotoneCurve: ChartCurve = {
    line: (points) => buildMonotonePath(points.map(([x, y]) => ({ x, y }))),
    area: (top, bottom) => {
        if (top.length === 0 || bottom.length === 0) {
            return "";
        }
        const firstTop = top[0];
        const firstBottom = bottom[0];
        const lastBottom = bottom[bottom.length - 1];
        if (!firstTop || !firstBottom || !lastBottom) {
            return "";
        }
        if (top.length === 1) {
            const half = 8;
            const x0 = (firstTop[0] - half).toFixed(1);
            const x1 = (firstTop[0] + half).toFixed(1);
            const yTop = firstTop[1].toFixed(1);
            const yBot = firstBottom[1].toFixed(1);
            return `M${x0},${yTop} L${x1},${yTop} L${x1},${yBot} L${x0},${yBot} Z`;
        }
        const topPath = buildMonotonePath(top.map(([x, y]) => ({ x, y })));
        return `${topPath} L${lastBottom[0].toFixed(1)},${lastBottom[1].toFixed(1)} L${firstBottom[0].toFixed(1)},${firstBottom[1].toFixed(1)} Z`;
    },
};

function computeNiceMax(seriesList: readonly ChartSeries[]): number {
    let max = 0;
    for (const s of seriesList) {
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
}

const leftSeries = computed(() => props.series.filter((s) => s.yAxis !== "right"));
const rightSeries = computed(() => props.series.filter((s) => s.yAxis === "right"));
const hasRightAxis = computed(() => rightSeries.value.length > 0);

const leftMaxValue = computed(() =>
    computeNiceMax(leftSeries.value.length > 0 ? leftSeries.value : props.series),
);
const rightMaxValue = computed(() => computeNiceMax(rightSeries.value));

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

function formatYAxisTick(val: number, maxVal: number): string {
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

function formatPointValue(v: number, seriesUnit?: string): string {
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
    const unit = seriesUnit ?? props.unit;
    return unit ? `${formatted} ${unit}` : formatted;
}

function areaTopOpacity(series: ChartSeries, index: number): number {
    if (props.series.length === 1) {
        return 0.18;
    }
    if (series.dashed) {
        return 0.06;
    }
    return index === 0 ? 0.14 : 0.08;
}

const seriesById = computed(() => {
    const map = new Map<string, { item: ChartSeries; order: number }>();
    props.series.forEach((item, order) => {
        map.set(item.id, { item, order });
    });
    return map;
});

const validMarkers = computed<ChartVerticalMarker[]>(() => {
    const xMax = Math.max(0, props.labels.length - 1);
    return (props.markers ?? []).filter(
        (m) => Number.isFinite(m.x) && m.x >= 0 && m.x <= xMax,
    );
});

const chartDefinition = computed(() => {
    const count = props.labels.length;
    const isSinglePoint = count === 1;
    const xDomain: [number, number] = isSinglePoint ? [-0.5, 0.5] : [0, Math.max(1, count - 1)];
    const yMax = leftMaxValue.value;
    const y2Max = rightMaxValue.value;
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

    const rowsBySeriesId = new Map<string, PlotRow[]>();
    for (const s of props.series) {
        rowsBySeriesId.set(
            s.id,
            props.labels.map((_, i) => ({
                idx: i,
                seriesId: s.id,
                value: Number.isFinite(s.values[i]) ? Math.max(0, s.values[i] ?? 0) : 0,
            })),
        );
    }

    const buildLeftMarks = (seriesList: readonly ChartSeries[]) => {
        const areas = seriesList.map((s) => {
            const idx = seriesById.value.get(s.id)?.order ?? 0;
            const gradId = gradients[idx]?.id ?? `area-${chartUid}-${idx}`;
            const rows = rowsBySeriesId.get(s.id) ?? [];
            return decorative(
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
            );
        });
        const lines = seriesList.map((s) => {
            const rows = rowsBySeriesId.get(s.id) ?? [];
            return lineY(rows, {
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
            });
        });
        const dots = isSinglePoint
            ? seriesList.map((s) => {
                  const rows = rowsBySeriesId.get(s.id) ?? [];
                  return decorative(
                      dot(rows, {
                          id: `${s.id}-dot`,
                          x: "idx",
                          y: "value",
                          z: "seriesId",
                          color: "seriesId",
                          r: 4,
                          stroke: "var(--chart-ring)",
                          strokeWidth: 1.5,
                      }),
                  );
              })
            : [];
        return { areas, lines, dots };
    };

    const buildRightMarks = (seriesList: readonly ChartSeries[]) => {
        const areas = seriesList.map((s) => {
            const idx = seriesById.value.get(s.id)?.order ?? 0;
            const gradId = gradients[idx]?.id ?? `area-${chartUid}-${idx}`;
            const rows = rowsBySeriesId.get(s.id) ?? [];
            return decorative(
                areaY(rows, {
                    x: "idx",
                    y1: 0,
                    y2: "value",
                    z: "seriesId",
                    color: "seriesId",
                    yScale: "y2",
                    curve: monotoneCurve,
                    fill: `url(#${gradId})`,
                    fillOpacity: 1,
                }),
            );
        });
        const lines = seriesList.map((s) => {
            const rows = rowsBySeriesId.get(s.id) ?? [];
            return lineY(rows, {
                id: s.id,
                x: "idx",
                y: "value",
                z: "seriesId",
                color: "seriesId",
                yScale: "y2",
                curve: monotoneCurve,
                strokeWidth: 1.75,
                strokeDasharray: s.dashed ? "4 3" : undefined,
                lineCap: "round",
                lineJoin: "round",
            });
        });
        const dots = isSinglePoint
            ? seriesList.map((s) => {
                  const rows = rowsBySeriesId.get(s.id) ?? [];
                  return decorative(
                      dot(rows, {
                          id: `${s.id}-dot`,
                          x: "idx",
                          y: "value",
                          z: "seriesId",
                          color: "seriesId",
                          yScale: "y2",
                          r: 4,
                          stroke: "var(--chart-ring)",
                          strokeWidth: 1.5,
                      }),
                  );
              })
            : [];
        return { areas, lines, dots };
    };

    const deployRuleMarks =
        validMarkers.value.length > 0
            ? [
                  decorative(
                      ruleX(validMarkers.value, {
                          x: "x",
                          stroke: "var(--chart-deploy)",
                          strokeOpacity: 0.7,
                          strokeWidth: 1,
                          strokeDasharray: "3 3",
                      }),
                  ),
              ]
            : [];

    const crosshairMark = crosshair({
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
    });

    const xScaleConfig = {
        scale: scaleLinear().domain(xDomain),
        axis: {
            line: { stroke: "var(--ui-border)", strokeWidth: 1 },
            ticks: {
                values: xTickValues.value,
                line: false as const,
                padding: 8,
                format: (v: number) => props.labels[Math.round(v)] ?? "",
            },
            tickLabels: {
                fontSize: 12,
                thin: { minGap: 32, priority: "ends" as const },
            },
        },
    };

    const yScaleConfig = {
        scale: scaleLinear().domain([0, yMax]),
        grid: {
            stroke: "var(--ui-border)",
            strokeOpacity: 0.55,
            strokeWidth: 1,
        },
        axis: {
            line: false as const,
            ticks: {
                values: [0, yMax * 0.25, yMax * 0.5, yMax * 0.75, yMax],
                line: false as const,
                padding: 8,
                format: (v: number) => formatYAxisTick(v, yMax),
            },
            tickLabels: {
                fontSize: 12,
            },
        },
    };

    const commonConfig = {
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
        svgAnimation: false,
        focus: "group-x" as const,
        maxFocusDistance: Number.POSITIVE_INFINITY,
    };

    if (hasRightAxis.value) {
        const left = buildLeftMarks(leftSeries.value);
        const right = buildRightMarks(rightSeries.value);
        return defineChart({
            ...commonConfig,
            marks: [
                ...left.areas,
                ...right.areas,
                ...deployRuleMarks,
                ...left.lines,
                ...right.lines,
                ...left.dots,
                ...right.dots,
                crosshairMark,
            ],
            scales: {
                x: xScaleConfig,
                y: yScaleConfig,
                y2: {
                    channel: "y" as const,
                    side: "right" as const,
                    scale: scaleLinear().domain([0, y2Max]),
                    grid: false as const,
                    axis: {
                        line: false as const,
                        ticks: {
                            values: [0, y2Max * 0.25, y2Max * 0.5, y2Max * 0.75, y2Max],
                            line: false as const,
                            padding: 8,
                            format: (v: number) => formatYAxisTick(v, y2Max),
                        },
                        tickLabels: {
                            fontSize: 12,
                        },
                    },
                },
            },
            margin: { top: 10, right: 42, bottom: 24 },
        });
    }

    const single = buildLeftMarks(props.series);
    return defineChart({
        ...commonConfig,
        marks: [...single.areas, ...deployRuleMarks, ...single.lines, ...single.dots, crosshairMark],
        scales: {
            x: xScaleConfig,
            y: yScaleConfig,
        },
        margin: { top: 10, right: 20, bottom: 24 },
    });
});

interface TooltipRowDisplay {
    id: string;
    label: string;
    color: string;
    value: string;
}

interface TooltipDisplay {
    title: string;
    rows: TooltipRowDisplay[];
    nearbyMarkers: readonly ChartVerticalMarker[];
    pointCount: number;
}

const EMPTY_MARKERS: readonly ChartVerticalMarker[] = [];

const resolvedSeriesMeta = computed(() =>
    props.series.map((item) => ({
        id: item.id,
        label: item.label,
        color: item.color,
        unit: item.unit ?? (item.yAxis === "right" ? props.rightUnit : props.unit),
    })),
);

const nearbyMarkersByIndex = computed<Map<number, ChartVerticalMarker[]>>(() => {
    const map = new Map<number, ChartVerticalMarker[]>();
    const maxIdx = props.labels.length - 1;
    if (maxIdx < 0 || validMarkers.value.length === 0) {
        return map;
    }
    for (const marker of validMarkers.value) {
        const minI = Math.max(0, Math.ceil(marker.x - 0.65));
        const maxI = Math.min(maxIdx, Math.floor(marker.x + 0.65));
        for (let i = minI; i <= maxI; i++) {
            const list = map.get(i);
            if (!list) {
                map.set(i, [marker]);
            } else if (list.length < 2) {
                list.push(marker);
            }
        }
    }
    return map;
});

// Cache computed tooltip payloads per xIdx; resets automatically when series/labels/markers change.
const tooltipCache = computed<Map<number, TooltipDisplay>>(() => {
    void props.labels;
    void resolvedSeriesMeta.value;
    void nearbyMarkersByIndex.value;
    void props.series;
    return new Map<number, TooltipDisplay>();
});

function buildTooltipDisplay(points: readonly ChartPoint<unknown>[]): TooltipDisplay {
    const first = points[0];
    const xIdx = typeof first?.xValue === "number" ? Math.round(first.xValue) : -1;
    const cache = tooltipCache.value;
    if (xIdx >= 0) {
        const cached = cache.get(xIdx);
        if (cached && cached.pointCount === points.length) {
            return cached;
        }
    }

    const title = xIdx >= 0 ? (props.labels[xIdx] ?? "") : "";
    const metaList = resolvedSeriesMeta.value;
    const rows: TooltipRowDisplay[] = [];

    for (let i = 0; i < metaList.length; i++) {
        const meta = metaList[i]!;
        let value: number | undefined;
        for (let j = 0; j < points.length; j++) {
            const datum = points[j]?.datum as Partial<PlotRow> | null;
            if (datum && datum.seriesId === meta.id && typeof datum.value === "number") {
                value = datum.value;
                break;
            }
        }
        if (value !== undefined) {
            rows.push({
                id: meta.id,
                label: meta.label,
                color: meta.color,
                value: formatPointValue(value, meta.unit),
            });
        }
    }

    const display: TooltipDisplay = {
        title,
        rows,
        nearbyMarkers: xIdx >= 0 ? (nearbyMarkersByIndex.value.get(xIdx) ?? EMPTY_MARKERS) : EMPTY_MARKERS,
        pointCount: points.length,
    };
    if (xIdx >= 0) {
        cache.set(xIdx, display);
    }
    return display;
}
</script>

<template>
    <UChart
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
                'min-w-[164px] rounded-lg border border-neutral-200 bg-white/95 px-3 py-2 text-[13px] shadow-sm backdrop-blur-sm ring-0 dark:border-neutral-800 dark:bg-neutral-950/95',
        }"
    >
        <template #tooltip="{ points }">
            <template v-for="(tip, idx) in [buildTooltipDisplay(points)]" :key="idx">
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
                <div
                    v-if="tip.nearbyMarkers.length > 0"
                    class="mt-2 border-t border-neutral-200 pt-1.5 dark:border-neutral-800"
                >
                    <div
                        v-for="marker in tip.nearbyMarkers"
                        :key="marker.id"
                        class="flex items-center justify-between gap-3 text-[12px] text-neutral-600 dark:text-neutral-300"
                    >
                        <span class="inline-flex items-center gap-1.5">
                            <span
                                class="h-2.5 w-0 border-l border-dashed border-neutral-400 dark:border-neutral-500"
                                aria-hidden="true"
                            />
                            <span>{{ marker.label }}</span>
                        </span>
                        <span v-if="marker.detail" class="tabular-nums text-neutral-500 dark:text-neutral-400">
                            {{ marker.detail }}
                        </span>
                    </div>
                </div>
            </template>
        </template>
    </UChart>
</template>
