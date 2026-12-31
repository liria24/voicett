<script setup lang="ts">
import { areaY, defineChart, lineY } from "@tanstack/charts";
import type { ChartCurve, ChartLinearGradient, ChartPoint } from "@tanstack/charts";
import { crosshair } from "@tanstack/charts/crosshair";
import { dot } from "@tanstack/charts/dot";
import { decorative } from "@tanstack/charts/mark/decorative";
import { ruleX, ruleY } from "@tanstack/charts/rule";
import { scaleLinear } from "@tanstack/charts/scales/linear";
import { scaleOrdinal } from "@tanstack/charts/scales/ordinal";
import { text as textMark } from "@tanstack/charts/text";
import type {
    ChartKpiTone,
    ChartPointHighlight,
    ChartReferenceLine,
    ChartTooltipNote,
} from "~~/shared/types/dashboard";
import {
    areaTopOpacity,
    computeNiceMax,
    computeXTickValues,
    computeYAxisTicks,
    formatPointValue,
    formatYAxisTick,
} from "~~/shared/utils/chart-format";
import { buildMonotonePath } from "~~/shared/utils/spline";

import type { ChartSeries, ChartVerticalMarker } from "./LineChart.vue";

interface PlotRow {
    idx: number;
    seriesId: string;
    value: number | null;
}

const props = defineProps<{
    title: string;
    labels: string[];
    tooltipLabels?: string[];
    series: ChartSeries[];
    unit?: string;
    rightUnit?: string;
    leftAxisPrefix?: string;
    compactTicks?: boolean;
    emptyValueLabel?: string;
    markers?: ChartVerticalMarker[];
    referenceLines?: readonly ChartReferenceLine[];
    pointHighlights?: readonly ChartPointHighlight[];
    tooltipFootnotes?: readonly (readonly ChartTooltipNote[] | null)[];
    aspectRatio: number;
    yMaxOverride?: number;
}>();

const chartUid = useId().replaceAll(/[^a-zA-Z0-9_-]/g, "");

const monotoneCurve = computed<ChartCurve>(() => ({
    line: (points) => buildMonotonePath(points.map(([x, y]) => ({ x, y }))),
    area: (top, bottom) => {
        if (top.length === 0 || bottom.length === 0) {
            return "";
        }
        const firstTop = top[0];
        const firstBottom = bottom[0];
        const lastBottom = bottom.at(-1);
        if (!firstTop || !firstBottom || !lastBottom) {
            return "";
        }
        if (top.length === 1) {
            // Only draw a narrow strip when the entire dataset is 1 point;
            // on multi-slot gapped series, isolated points are rendered cleanly as dots.
            if (props.labels.length > 1) {
                return "";
            }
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
}));

const rawLeftSeries = computed(() => props.series.filter((s) => s.yAxis !== "right"));
const rawRightSeries = computed(() => props.series.filter((s) => s.yAxis === "right"));
// If the user hides all left-axis series via legend toggle, promote remaining right-axis series
// onto the primary left `y` scale so gridlines and ticks always render cleanly.
const promotedRightToLeft = computed(
    () => rawLeftSeries.value.length === 0 && rawRightSeries.value.length > 0,
);
const leftSeries = computed(() =>
    promotedRightToLeft.value ? rawRightSeries.value : rawLeftSeries.value,
);
const rightSeries = computed(() => (promotedRightToLeft.value ? [] : rawRightSeries.value));
const hasRightAxis = computed(() => rightSeries.value.length > 0);

const leftMaxValue = computed(() => {
    if (
        typeof props.yMaxOverride === "number" &&
        Number.isFinite(props.yMaxOverride) &&
        props.yMaxOverride > 0
    ) {
        return props.yMaxOverride;
    }
    return computeNiceMax(leftSeries.value.length > 0 ? leftSeries.value : props.series);
});
const rightMaxValue = computed(() => computeNiceMax(rightSeries.value));
const xTickValues = computed<number[]>(() => computeXTickValues(props.labels.length));

const seriesById = computed(() => {
    const map = new Map<string, { item: ChartSeries; order: number }>();
    props.series.forEach((item, order) => {
        map.set(item.id, { item, order });
    });
    return map;
});

const populatedIndices = computed<number[]>(() => {
    const out: number[] = [];
    for (let i = 0; i < props.labels.length; i++) {
        const hasVal = props.series.some((s) => {
            const v = s.values[i];
            return typeof v === "number" && Number.isFinite(v);
        });
        if (hasVal) {
            out.push(i);
        }
    }
    return out;
});

const hasNullSlots = computed(() => populatedIndices.value.length < props.labels.length);

const validMarkers = computed<ChartVerticalMarker[]>(() => {
    const xMax = Math.max(0, props.labels.length - 1);
    return (props.markers ?? []).filter((m) => Number.isFinite(m.x) && m.x >= 0 && m.x <= xMax);
});

const chartDefinition = computed(() => {
    const count = props.labels.length;
    const isSinglePoint = count === 1;
    const xDomain: [number, number] = isSinglePoint ? [-0.5, 0.5] : [0, Math.max(1, count - 1)];
    const xEnd = isSinglePoint ? 0.5 : Math.max(1, count - 1);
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
            {
                offset: 0,
                color: s.color,
                opacity: areaTopOpacity(props.series.length, idx, s.dashed),
            },
            { offset: 1, color: s.color, opacity: 0.01 },
        ],
    }));

    const rowsBySeriesId = new Map<string, PlotRow[]>();
    const dotRowsBySeriesId = new Map<
        string,
        Array<{ idx: number; seriesId: string; value: number }>
    >();
    for (const s of props.series) {
        const rows: PlotRow[] = props.labels.map((_, i) => {
            const raw = s.values[i];
            return {
                idx: i,
                seriesId: s.id,
                value: typeof raw === "number" && Number.isFinite(raw) ? Math.max(0, raw) : null,
            };
        });
        rowsBySeriesId.set(s.id, rows);

        // Render visible dot markers for isolated points (or single-point datasets) so
        // non-contiguous active slots never disappear between null gaps.
        const isolatedDots: Array<{ idx: number; seriesId: string; value: number }> = [];
        for (let i = 0; i < rows.length; i++) {
            const cur = rows[i]!;
            if (cur.value === null) {
                continue;
            }
            const prevVal = i > 0 ? rows[i - 1]!.value : null;
            const nextVal = i < rows.length - 1 ? rows[i + 1]!.value : null;
            if (isSinglePoint || (prevVal === null && nextVal === null)) {
                isolatedDots.push({ idx: cur.idx, seriesId: cur.seriesId, value: cur.value });
            }
        }
        if (isolatedDots.length > 0) {
            dotRowsBySeriesId.set(s.id, isolatedDots);
        }
    }

    const activeCurve = monotoneCurve.value;

    function buildAxisMarks<YScale extends "y2" | undefined = undefined>(
        seriesList: readonly ChartSeries[],
        yScale?: YScale,
    ) {
        const areas = seriesList.flatMap((s) => {
            if (s.fill === false) {
                return [];
            }
            const idx = seriesById.value.get(s.id)?.order ?? 0;
            const gradId = gradients[idx]?.id ?? `area-${chartUid}-${idx}`;
            const rows = rowsBySeriesId.get(s.id) ?? [];
            return [
                decorative(
                    areaY(rows, {
                        x: "idx",
                        y1: 0,
                        y2: "value",
                        z: "seriesId",
                        color: "seriesId",
                        yScale,
                        curve: activeCurve,
                        fill: `url(#${gradId})`,
                        fillOpacity: 1,
                    }),
                ),
            ];
        });
        const lines = seriesList.map((s) => {
            const rows = rowsBySeriesId.get(s.id) ?? [];
            return lineY(rows, {
                id: s.id,
                x: "idx",
                y: "value",
                z: "seriesId",
                color: "seriesId",
                yScale,
                curve: activeCurve,
                strokeWidth: s.dashed ? 1.5 : 1.75,
                strokeDasharray: s.dashed ? "4 3" : undefined,
                lineCap: "round",
                lineJoin: "round",
            });
        });
        const dots = seriesList.flatMap((s) => {
            const dotRows = dotRowsBySeriesId.get(s.id);
            if (!dotRows || dotRows.length === 0) {
                return [];
            }
            return [
                decorative(
                    dot(dotRows, {
                        id: `${s.id}-dot`,
                        x: "idx",
                        y: "value",
                        z: "seriesId",
                        color: "seriesId",
                        yScale,
                        r: 3.5,
                        stroke: "var(--chart-ring)",
                        strokeWidth: 1.5,
                    }),
                ),
            ];
        });
        return { areas, lines, dots };
    }

    function buildReferenceMarks<YScale extends "y2" | undefined = undefined>(
        axis: "left" | "right",
        axisMax: number,
        yScale?: YScale,
    ) {
        const refs = (props.referenceLines ?? []).filter((r) => {
            const targetAxis = r.yAxis ?? "left";
            return (
                targetAxis === axis && Number.isFinite(r.value) && r.value > 0 && r.value <= axisMax
            );
        });
        return refs.flatMap((ref) => {
            const color = ref.color ?? "var(--chart-2)";
            const rule = decorative(
                ruleY([ref], {
                    id: `ref-${ref.id}`,
                    y: "value",
                    yScale,
                    stroke: color,
                    strokeOpacity: 0.55,
                    strokeWidth: 1,
                    strokeDasharray: "3 3",
                }),
            );
            if (!ref.label) {
                return [rule];
            }
            const labelTextColor = ref.labelColor ?? "var(--ui-text-toned)";
            const dy = ref.value / axisMax > 0.85 ? 11 : -5;
            const label = decorative(
                textMark([{ x: xEnd, y: ref.value, label: ref.label }], {
                    id: `ref-label-${ref.id}`,
                    x: "x",
                    y: "y",
                    text: "label",
                    yScale,
                    anchor: "end",
                    dy,
                    fontSize: 10,
                    fill: labelTextColor,
                }),
            );
            return [rule, label];
        });
    }

    function buildHighlightMarks<YScale extends "y2" | undefined = undefined>(
        axis: "left" | "right",
        yScale?: YScale,
    ) {
        const xMax = Math.max(0, count - 1);
        const byColor = new Map<string, ChartPointHighlight[]>();
        for (const h of props.pointHighlights ?? []) {
            const targetAxis = h.yAxis ?? "left";
            if (
                targetAxis !== axis ||
                !Number.isFinite(h.x) ||
                !Number.isFinite(h.y) ||
                h.x < 0 ||
                h.x > xMax ||
                h.y < 0
            ) {
                continue;
            }
            const bucket = byColor.get(h.color);
            if (bucket) {
                bucket.push(h);
            } else {
                byColor.set(h.color, [h]);
            }
        }
        return Array.from(byColor.entries()).map(([color, pts], idx) =>
            decorative(
                dot(pts, {
                    id: `highlight-${axis}-${idx}`,
                    key: "id",
                    x: "x",
                    y: "y",
                    yScale,
                    r: 4,
                    fill: color,
                    stroke: "var(--chart-ring)",
                    strokeWidth: 1.5,
                }),
            ),
        );
    }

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
                padding: 10,
                format: (v: number) => props.labels[Math.round(v)] ?? "",
            },
            tickLabels: {
                fontSize: 12,
                thin: { minGap: 32, priority: "ends" as const },
            },
        },
    };

    const yTickOpts = {
        prefix: props.leftAxisPrefix,
        compact: props.compactTicks,
    };
    const leftTicks = computeYAxisTicks(yMax);
    const rightTicks = hasRightAxis.value ? computeYAxisTicks(y2Max) : [];

    let maxLeftChars = 1;
    for (const tick of leftTicks) {
        const len = formatYAxisTick(tick, yMax, yTickOpts).length;
        if (len > maxLeftChars) {
            maxLeftChars = len;
        }
    }
    const leftMargin = Math.max(42, Math.ceil(maxLeftChars * 7.5) + 14);

    let maxRightChars = 1;
    for (const tick of rightTicks) {
        const len = formatYAxisTick(tick, y2Max, { compact: props.compactTicks }).length;
        if (len > maxRightChars) {
            maxRightChars = len;
        }
    }
    const rightMargin = hasRightAxis.value ? Math.max(46, Math.ceil(maxRightChars * 7.5) + 14) : 20;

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
                values: leftTicks,
                line: false as const,
                padding: 8,
                format: (v: number) => formatYAxisTick(v, yMax, yTickOpts),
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
        // Prevent crosshair from snapping across wide idle/outage gaps onto distant active points.
        maxFocusDistance: hasNullSlots.value ? 28 : Number.POSITIVE_INFINITY,
    };

    if (hasRightAxis.value) {
        const left = buildAxisMarks(leftSeries.value);
        const right = buildAxisMarks(rightSeries.value, "y2");
        const leftRefs = buildReferenceMarks("left", yMax);
        const rightRefs = buildReferenceMarks("right", y2Max, "y2");
        const leftHighlights = buildHighlightMarks("left");
        const rightHighlights = buildHighlightMarks("right", "y2");
        return defineChart({
            ...commonConfig,
            marks: [
                ...left.areas,
                ...right.areas,
                ...deployRuleMarks,
                ...leftRefs,
                ...rightRefs,
                ...left.lines,
                ...right.lines,
                ...left.dots,
                ...right.dots,
                ...leftHighlights,
                ...rightHighlights,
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
                            values: rightTicks,
                            line: false as const,
                            padding: 8,
                            format: (v: number) =>
                                formatYAxisTick(v, y2Max, { compact: props.compactTicks }),
                        },
                        tickLabels: {
                            fontSize: 12,
                        },
                    },
                },
            },
            margin: { top: 14, right: rightMargin, bottom: 28, left: leftMargin },
        });
    }

    const singleAxis: "left" | "right" = promotedRightToLeft.value ? "right" : "left";
    const single = buildAxisMarks(props.series);
    const singleRefs = buildReferenceMarks(singleAxis, yMax);
    const singleHighlights = buildHighlightMarks(singleAxis);
    return defineChart({
        ...commonConfig,
        marks: [
            ...single.areas,
            ...deployRuleMarks,
            ...singleRefs,
            ...single.lines,
            ...single.dots,
            ...singleHighlights,
            crosshairMark,
        ],
        scales: {
            x: xScaleConfig,
            y: yScaleConfig,
        },
        margin: { top: 14, right: 20, bottom: 28, left: leftMargin },
    });
});

interface TooltipRowDisplay {
    id: string;
    label: string;
    color: string;
    dashed?: boolean;
    value: string;
}

interface TooltipDisplay {
    title: string;
    rows: TooltipRowDisplay[];
    footnotes: readonly ChartTooltipNote[];
    nearbyMarkers: readonly ChartVerticalMarker[];
    pointCount: number;
}

const EMPTY_MARKERS: readonly ChartVerticalMarker[] = [];
const EMPTY_NOTES: readonly ChartTooltipNote[] = [];

const resolvedSeriesMeta = computed(() =>
    props.series.map((item) => ({
        id: item.id,
        label: item.label,
        color: item.color,
        dashed: item.dashed,
        unit: item.unit ?? (item.yAxis === "right" ? props.rightUnit : props.unit),
        unitPrefix: item.unitPrefix,
    })),
);

const nearbyMarkersByIndex = computed<Map<number, ChartVerticalMarker[]>>(() => {
    const map = new Map<number, ChartVerticalMarker[]>();
    const maxIdx = props.labels.length - 1;
    const populated = populatedIndices.value;
    if (maxIdx < 0 || validMarkers.value.length === 0 || populated.length === 0) {
        return map;
    }
    const populatedSet = new Set(populated);
    const pushMarker = (idx: number, marker: ChartVerticalMarker): void => {
        const list = map.get(idx);
        if (!list) {
            map.set(idx, [marker]);
        } else if (list.length < 2 && !list.some((m) => m.id === marker.id)) {
            list.push(marker);
        }
    };

    for (const marker of validMarkers.value) {
        const minI = Math.max(0, Math.ceil(marker.x - 0.65));
        const maxI = Math.min(maxIdx, Math.floor(marker.x + 0.65));
        let attached = false;
        for (let i = minI; i <= maxI; i++) {
            if (populatedSet.has(i)) {
                pushMarker(i, marker);
                attached = true;
            }
        }
        // If a deployment landed inside a null gap, attach it to the nearest populated point(s)
        // on either side so operators can still inspect it via tooltip.
        if (!attached) {
            let bestDist = Number.POSITIVE_INFINITY;
            let nearestIdx: number | null = null;
            for (const pIdx of populated) {
                const dist = Math.abs(pIdx - marker.x);
                if (dist < bestDist) {
                    bestDist = dist;
                    nearestIdx = pIdx;
                }
            }
            if (nearestIdx !== null) {
                pushMarker(nearestIdx, marker);
            }
        }
    }
    return map;
});

// Cache computed tooltip payloads per xIdx; resets automatically when series/labels/markers change.
const tooltipCache = computed<Map<number, TooltipDisplay>>(() => {
    void props.labels;
    void props.tooltipLabels;
    void props.tooltipFootnotes;
    void resolvedSeriesMeta.value;
    void nearbyMarkersByIndex.value;
    void props.series;
    return new Map<number, TooltipDisplay>();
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
            return "text-neutral-600 dark:text-neutral-300";
    }
}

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

    const title = xIdx >= 0 ? (props.tooltipLabels?.[xIdx] ?? props.labels[xIdx] ?? "") : "";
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
                dashed: meta.dashed,
                value: formatPointValue(value, meta.unit, meta.unitPrefix),
            });
        }
    }

    const rawNotes = xIdx >= 0 ? (props.tooltipFootnotes?.[xIdx] ?? EMPTY_NOTES) : EMPTY_NOTES;

    const display: TooltipDisplay = {
        title,
        rows,
        footnotes: rawNotes,
        nearbyMarkers:
            xIdx >= 0 ? (nearbyMarkersByIndex.value.get(xIdx) ?? EMPTY_MARKERS) : EMPTY_MARKERS,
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
            root: 'select-none tabular-nums [&_text]:font-mono',
            tooltip:
                'min-w-44 rounded-lg border border-neutral-200 bg-white/95 px-3 py-2 text-[12.5px]/5 shadow-md backdrop-blur-sm ring-0 dark:border-neutral-800 dark:bg-neutral-950/95',
        }"
    >
        <template #tooltip="{ points }">
            <template v-for="(tip, idx) in [buildTooltipDisplay(points)]" :key="idx">
                <p
                    v-if="tip.title"
                    class="mb-1.5 font-mono font-medium tabular-nums text-neutral-950 dark:text-white"
                >
                    {{ tip.title }}
                </p>
                <p v-if="tip.rows.length === 0" class="text-neutral-500 dark:text-neutral-400">
                    {{ emptyValueLabel ?? "No samples" }}
                </p>
                <div v-else class="space-y-1">
                    <div
                        v-for="row in tip.rows"
                        :key="row.id"
                        class="flex items-center justify-between gap-4 tabular-nums"
                    >
                        <span
                            class="inline-flex items-center gap-1.5 text-neutral-500 dark:text-neutral-400"
                        >
                            <span
                                v-if="row.dashed"
                                class="w-2.5 shrink-0 border-t-[1.5px] border-dashed"
                                :style="{ borderColor: row.color }"
                                aria-hidden="true"
                            />
                            <span
                                v-else
                                class="size-1.5 shrink-0 rounded-full"
                                :style="{ backgroundColor: row.color }"
                                aria-hidden="true"
                            />
                            <span>{{ row.label }}</span>
                        </span>
                        <span class="font-mono font-medium text-neutral-950 dark:text-white">
                            {{ row.value }}
                        </span>
                    </div>
                </div>
                <div
                    v-if="tip.footnotes.length > 0"
                    class="mt-2 space-y-1 border-t border-neutral-100 pt-1.5 font-mono text-[11.5px]/4 tabular-nums dark:border-neutral-900"
                >
                    <template v-for="(note, nIdx) in tip.footnotes" :key="`note-${nIdx}`">
                        <div v-if="note.label" class="flex items-center justify-between gap-3">
                            <span
                                class="inline-flex items-center gap-1.5 text-neutral-500 dark:text-neutral-400"
                            >
                                <span
                                    v-if="note.dotColor"
                                    class="size-1.5 shrink-0 rounded-full"
                                    :style="{ backgroundColor: note.dotColor }"
                                    aria-hidden="true"
                                />
                                <span>{{ note.label }}</span>
                            </span>
                            <span :class="noteToneClass(note.tone)">
                                {{ note.value }}
                            </span>
                        </div>
                        <p v-else :class="noteToneClass(note.tone)">
                            {{ note.value }}
                        </p>
                    </template>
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
                        <span
                            v-if="marker.detail"
                            class="tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ marker.detail }}
                        </span>
                    </div>
                </div>
            </template>
        </template>
    </UChart>
</template>
