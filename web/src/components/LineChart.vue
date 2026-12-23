<script setup lang="ts">
import { type CSSProperties, computed, ref } from "vue";

export interface ChartSeries {
    id: string;
    label: string;
    color: string;
    values: number[];
    fill?: boolean;
    dashed?: boolean;
}

interface HitRegion {
    idx: number;
    x: number;
    width: number;
}

const props = defineProps<{
    title: string;
    labels: string[];
    series: ChartSeries[];
    unit?: string;
    height?: number;
}>();

const hoverIndex = ref<number | null>(null);

const svgWidth = 640;
const svgHeight = computed(() => props.height ?? 196);
const padLeft = 42;
const padRight = 12;
const padTop = 12;
const padBottom = 24;

const plotWidth = computed(() => svgWidth - padLeft - padRight);
const plotHeight = computed(() => svgHeight.value - padTop - padBottom);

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

function xFor(index: number): number {
    const count = props.labels.length;
    if (count <= 1) {
        return padLeft + plotWidth.value / 2;
    }
    return padLeft + (index / (count - 1)) * plotWidth.value;
}

function yFor(value: number): number {
    const clamped = Number.isFinite(value) && value > 0 ? value : 0;
    return padTop + plotHeight.value - (clamped / maxValue.value) * plotHeight.value;
}

const hitRegions = computed<HitRegion[]>(() => {
    const count = props.labels.length;
    if (count === 0) {
        return [];
    }
    if (count === 1) {
        return [{ idx: 0, x: padLeft, width: plotWidth.value }];
    }
    const rightBound = svgWidth - padRight;
    const regions: HitRegion[] = [];
    for (let idx = 0; idx < count; idx++) {
        const left = idx === 0 ? padLeft : (xFor(idx - 1) + xFor(idx)) / 2;
        const right = idx === count - 1 ? rightBound : (xFor(idx) + xFor(idx + 1)) / 2;
        regions.push({
            idx,
            x: left,
            width: Math.max(0, right - left),
        });
    }
    return regions;
});

const tooltipStyle = computed<CSSProperties>(() => {
    if (hoverIndex.value === null) {
        return {};
    }
    const xPct = (xFor(hoverIndex.value) / svgWidth) * 100;
    if (xPct > 55) {
        const rightPct = Math.min(82, Math.max(2, 100 - xPct + 2));
        return { right: `${rightPct.toFixed(1)}%` };
    }
    const leftPct = Math.min(62, Math.max(8, xPct + 2));
    return { left: `${leftPct.toFixed(1)}%` };
});

const yTicks = computed(() => {
    const ticks: Array<{ y: number; label: string }> = [];
    const steps = 4;
    const maxVal = maxValue.value;
    for (let i = 0; i <= steps; i++) {
        const val = (maxVal / steps) * (steps - i);
        let formatted: string;
        if (val === 0) {
            formatted = "0";
        } else if (maxVal >= 10) {
            formatted = Math.round(val).toString();
        } else if (maxVal >= 1) {
            formatted = val.toFixed(1);
        } else {
            formatted = val.toFixed(2);
        }
        ticks.push({
            y: padTop + (plotHeight.value / steps) * i,
            label: formatted,
        });
    }
    return ticks;
});

const xTickIndices = computed(() => {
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

function buildLinePath(values: number[]): string {
    if (values.length === 0) {
        return "";
    }
    return values
        .map((v, i) => `${i === 0 ? "M" : "L"}${xFor(i).toFixed(1)},${yFor(v).toFixed(1)}`)
        .join(" ");
}

function buildAreaPath(values: number[]): string {
    if (values.length === 0) {
        return "";
    }
    const line = buildLinePath(values);
    const baseY = (padTop + plotHeight.value).toFixed(1);
    const lastX = xFor(values.length - 1).toFixed(1);
    const firstX = xFor(0).toFixed(1);
    return `${line} L${lastX},${baseY} L${firstX},${baseY} Z`;
}

function formatPointValue(v: number): string {
    if (!Number.isFinite(v)) {
        return "0";
    }
    const formatted = Number.isInteger(v)
        ? String(v)
        : v >= 10
          ? v.toFixed(1)
          : v.toFixed(2);
    return props.unit ? `${formatted} ${props.unit}` : formatted;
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
                    <svg width="14" height="6" viewBox="0 0 14 6" aria-hidden="true">
                        <line
                            x1="0"
                            y1="3"
                            x2="14"
                            y2="3"
                            :stroke="s.color"
                            stroke-width="2"
                            :stroke-dasharray="s.dashed ? '3 2' : undefined"
                        />
                    </svg>
                    <span>{{ s.label }}</span>
                </span>
            </div>
        </div>

        <div
            v-if="labels.length === 0"
            class="flex h-44 items-center justify-center text-[13px] text-neutral-500 dark:text-neutral-400"
        >
            No data for this range.
        </div>

        <div v-else class="relative" @mouseleave="hoverIndex = null">
            <svg
                :viewBox="`0 0 ${svgWidth} ${svgHeight}`"
                class="block h-auto w-full select-none overflow-hidden"
                role="img"
                :aria-label="title"
            >
                <g v-for="(tick, idx) in yTicks" :key="`y-${idx}`">
                    <line
                        :x1="padLeft"
                        :x2="svgWidth - padRight"
                        :y1="tick.y"
                        :y2="tick.y"
                        :class="
                            idx === yTicks.length - 1
                                ? 'stroke-neutral-200 dark:stroke-neutral-800'
                                : 'stroke-neutral-100 dark:stroke-neutral-900'
                        "
                        stroke-width="1"
                    />
                    <text
                        :x="padLeft - 8"
                        :y="tick.y + 3.5"
                        text-anchor="end"
                        class="fill-neutral-500 text-[12px] tabular-nums dark:fill-neutral-400"
                    >
                        {{ tick.label }}
                    </text>
                </g>

                <g v-for="s in series" :key="s.id">
                    <path
                        v-if="s.fill"
                        :d="buildAreaPath(s.values)"
                        :fill="s.color"
                        fill-opacity="0.06"
                    />
                    <path
                        :d="buildLinePath(s.values)"
                        fill="none"
                        :stroke="s.color"
                        stroke-width="1.75"
                        :stroke-dasharray="s.dashed ? '4 3' : undefined"
                        stroke-linejoin="round"
                        stroke-linecap="round"
                    />
                </g>

                <g v-if="hoverIndex !== null">
                    <line
                        :x1="xFor(hoverIndex)"
                        :x2="xFor(hoverIndex)"
                        :y1="padTop"
                        :y2="padTop + plotHeight"
                        class="stroke-neutral-300 dark:stroke-neutral-700"
                        stroke-dasharray="3 3"
                        stroke-width="1"
                    />
                    <circle
                        v-for="s in series"
                        :key="`pt-${s.id}`"
                        :cx="xFor(hoverIndex)"
                        :cy="yFor(s.values[hoverIndex] ?? 0)"
                        r="3.5"
                        :fill="s.color"
                        stroke="var(--chart-ring)"
                        stroke-width="1.5"
                    />
                </g>

                <g v-for="(idx, pos) in xTickIndices" :key="`x-${idx}`">
                    <text
                        :x="xFor(idx)"
                        :y="svgHeight - 4"
                        :text-anchor="
                            pos === 0
                                ? 'start'
                                : pos === xTickIndices.length - 1
                                  ? 'end'
                                  : 'middle'
                        "
                        class="fill-neutral-500 text-[12px] tabular-nums dark:fill-neutral-400"
                    >
                        {{ labels[idx] }}
                    </text>
                </g>

                <rect
                    v-for="region in hitRegions"
                    :key="`hit-${region.idx}`"
                    :x="region.x"
                    :y="padTop"
                    :width="region.width"
                    :height="plotHeight"
                    fill="transparent"
                    @mouseenter="hoverIndex = region.idx"
                />
            </svg>

            <div
                v-if="hoverIndex !== null"
                :style="tooltipStyle"
                class="pointer-events-none absolute top-1.5 z-10 min-w-[148px] rounded-lg border border-neutral-200 bg-white/95 px-3 py-2 text-[13px] shadow-sm backdrop-blur-sm dark:border-neutral-800 dark:bg-neutral-950/95"
            >
                <p class="mb-1.5 font-medium tabular-nums text-neutral-950 dark:text-white">
                    {{ labels[hoverIndex] }}
                </p>
                <div class="space-y-1">
                    <div
                        v-for="s in series"
                        :key="`tip-${s.id}`"
                        class="flex items-center justify-between gap-4 tabular-nums"
                    >
                        <span class="inline-flex items-center gap-1.5 text-neutral-500 dark:text-neutral-400">
                            <span
                                class="h-1.5 w-1.5 shrink-0 rounded-full"
                                :style="{ backgroundColor: s.color }"
                            />
                            <span>{{ s.label }}</span>
                        </span>
                        <span class="font-medium text-neutral-950 dark:text-white">
                            {{ formatPointValue(s.values[hoverIndex] ?? 0) }}
                        </span>
                    </div>
                </div>
            </div>
        </div>
    </section>
</template>
