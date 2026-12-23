<script setup lang="ts">
import { computed, ref } from "vue";

export interface ChartSeries {
    id: string;
    label: string;
    color: string;
    values: number[];
    fill?: boolean;
}

const props = defineProps<{
    title: string;
    subtitle?: string;
    labels: string[];
    series: ChartSeries[];
    unit?: string;
    height?: number;
}>();

const hoverIndex = ref<number | null>(null);

const svgWidth = 640;
const svgHeight = computed(() => props.height ?? 210);
const padLeft = 44;
const padRight = 14;
const padTop = 14;
const padBottom = 26;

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
    return max > 0 ? max * 1.12 : 1;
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

const yTicks = computed(() => {
    const ticks: Array<{ y: number; label: string }> = [];
    const steps = 4;
    for (let i = 0; i <= steps; i++) {
        const val = (maxValue.value / steps) * (steps - i);
        const formatted =
            val >= 100 ? Math.round(val).toString() : val >= 10 ? val.toFixed(1) : val.toFixed(2);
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
    const formatted = Number.isInteger(v) ? String(v) : v >= 10 ? v.toFixed(1) : v.toFixed(3);
    return props.unit ? `${formatted} ${props.unit}` : formatted;
}
</script>

<template>
    <UCard>
        <div class="mb-3 flex flex-wrap items-start justify-between gap-2">
            <div>
                <h3 class="text-sm font-semibold">{{ title }}</h3>
                <p v-if="subtitle" class="text-xs text-slate-500 dark:text-slate-400">
                    {{ subtitle }}
                </p>
            </div>
            <div class="flex flex-wrap items-center gap-3 text-xs">
                <span
                    v-for="s in series"
                    :key="s.id"
                    class="inline-flex items-center gap-1.5 text-slate-600 dark:text-slate-300"
                >
                    <span class="h-2.5 w-2.5 rounded-full" :style="{ backgroundColor: s.color }" />
                    <span>{{ s.label }}</span>
                </span>
            </div>
        </div>

        <div
            v-if="labels.length === 0"
            class="flex h-44 items-center justify-center rounded-lg border border-dashed border-slate-200 text-xs text-slate-500 dark:border-slate-800 dark:text-slate-400"
        >
            対象期間のデータがまだありません
        </div>

        <div v-else class="relative">
            <svg
                :viewBox="`0 0 ${svgWidth} ${svgHeight}`"
                class="h-auto w-full select-none overflow-visible"
                role="img"
                :aria-label="title"
                @mouseleave="hoverIndex = null"
            >
                <g v-for="(tick, idx) in yTicks" :key="`y-${idx}`">
                    <line
                        :x1="padLeft"
                        :x2="svgWidth - padRight"
                        :y1="tick.y"
                        :y2="tick.y"
                        class="stroke-slate-200 dark:stroke-slate-800"
                        stroke-width="1"
                    />
                    <text
                        :x="padLeft - 6"
                        :y="tick.y + 3"
                        text-anchor="end"
                        class="fill-slate-400 text-[10px] tabular-nums"
                    >
                        {{ tick.label }}
                    </text>
                </g>

                <g v-for="s in series" :key="s.id">
                    <path
                        v-if="s.fill"
                        :d="buildAreaPath(s.values)"
                        :fill="s.color"
                        fill-opacity="0.12"
                    />
                    <path
                        :d="buildLinePath(s.values)"
                        fill="none"
                        :stroke="s.color"
                        stroke-width="2"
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
                        class="stroke-slate-400 dark:stroke-slate-500"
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
                        stroke="white"
                        stroke-width="1.5"
                    />
                </g>

                <g v-for="idx in xTickIndices" :key="`x-${idx}`">
                    <text
                        :x="xFor(idx)"
                        :y="svgHeight - 6"
                        text-anchor="middle"
                        class="fill-slate-400 text-[10px] tabular-nums"
                    >
                        {{ labels[idx] }}
                    </text>
                </g>

                <rect
                    v-for="(_, idx) in labels"
                    :key="`hit-${idx}`"
                    :x="
                        labels.length <= 1
                            ? padLeft
                            : xFor(idx) - plotWidth / Math.max(1, labels.length - 1) / 2
                    "
                    :y="padTop"
                    :width="
                        labels.length <= 1
                            ? plotWidth
                            : plotWidth / Math.max(1, labels.length - 1)
                    "
                    :height="plotHeight"
                    fill="transparent"
                    @mouseenter="hoverIndex = idx"
                />
            </svg>

            <div
                v-if="hoverIndex !== null"
                class="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 rounded-md bg-slate-100 px-3 py-1.5 text-xs dark:bg-slate-800/80"
            >
                <span class="font-medium text-slate-700 dark:text-slate-200">
                    {{ labels[hoverIndex] }}
                </span>
                <span
                    v-for="s in series"
                    :key="`tip-${s.id}`"
                    class="inline-flex items-center gap-1.5 tabular-nums"
                >
                    <span class="h-2 w-2 rounded-full" :style="{ backgroundColor: s.color }" />
                    <span class="text-slate-500 dark:text-slate-400">{{ s.label }}:</span>
                    <span class="font-semibold">{{ formatPointValue(s.values[hoverIndex] ?? 0) }}</span>
                </span>
            </div>
        </div>
    </UCard>
</template>
