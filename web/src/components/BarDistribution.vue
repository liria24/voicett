<script setup lang="ts">
import { computed } from "vue";

export interface DistributionSegment {
    id: string;
    label: string;
    value: number;
    displayValue?: string;
    colorClass: string;
}

const props = defineProps<{
    title: string;
    subtitle?: string;
    segments: DistributionSegment[];
}>();

const total = computed(() =>
    props.segments.reduce((acc, seg) => acc + (Number.isFinite(seg.value) && seg.value > 0 ? seg.value : 0), 0),
);

function pct(value: number): number {
    if (total.value <= 0 || value <= 0) {
        return 0;
    }
    return (value / total.value) * 100;
}
</script>

<template>
    <UCard>
        <div class="mb-3">
            <h3 class="text-sm font-semibold">{{ title }}</h3>
            <p v-if="subtitle" class="text-xs text-slate-500 dark:text-slate-400">{{ subtitle }}</p>
        </div>

        <div
            v-if="total <= 0"
            class="rounded-lg border border-dashed border-slate-200 py-6 text-center text-xs text-slate-500 dark:border-slate-800 dark:text-slate-400"
        >
            集計データがありません
        </div>

        <template v-else>
            <div class="flex h-3 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                <div
                    v-for="seg in segments"
                    :key="seg.id"
                    :class="seg.colorClass"
                    :style="{ width: `${pct(seg.value).toFixed(2)}%` }"
                    :title="`${seg.label}: ${seg.displayValue ?? seg.value}`"
                />
            </div>

            <div class="mt-3 space-y-2">
                <div
                    v-for="seg in segments"
                    :key="`row-${seg.id}`"
                    class="flex items-center justify-between text-xs"
                >
                    <div class="flex items-center gap-2">
                        <span class="h-2.5 w-2.5 rounded-full" :class="seg.colorClass" />
                        <span class="font-medium text-slate-700 dark:text-slate-200">{{ seg.label }}</span>
                    </div>
                    <div class="flex items-center gap-2 tabular-nums text-slate-600 dark:text-slate-400">
                        <span class="font-semibold text-slate-900 dark:text-slate-100">
                            {{ seg.displayValue ?? seg.value }}
                        </span>
                        <span>({{ pct(seg.value).toFixed(1) }}%)</span>
                    </div>
                </div>
            </div>
        </template>
    </UCard>
</template>
