<script setup lang="ts">
import { computed } from "vue";

export interface DistributionSegment {
    id: string;
    label: string;
    value: number;
    displayValue?: string;
    detail?: string;
    colorClass: string;
}

const props = defineProps<{
    title: string;
    summary?: string;
    footnote?: string;
    segments: DistributionSegment[];
}>();

const total = computed(() =>
    props.segments.reduce(
        (acc, seg) => acc + (Number.isFinite(seg.value) && seg.value > 0 ? seg.value : 0),
        0,
    ),
);

function pct(value: number): number {
    if (total.value <= 0 || !Number.isFinite(value) || value <= 0) {
        return 0;
    }
    return (value / total.value) * 100;
}
</script>

<template>
    <section
        class="flex flex-col rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex items-baseline justify-between gap-2">
            <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                {{ title }}
            </h2>
            <span
                v-if="summary"
                class="text-[13px] text-neutral-500 tabular-nums dark:text-neutral-400"
            >
                {{ summary }}
            </span>
        </div>

        <div v-if="total <= 0" class="flex flex-1 items-center justify-center py-6">
            <UEmpty
                variant="naked"
                description="No data."
                :ui="{
                    root: 'p-0',
                    description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                }"
            />
        </div>

        <template v-else>
            <div
                class="flex h-2 w-full overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
            >
                <UTooltip
                    v-for="seg in segments"
                    :key="seg.id"
                    :text="`${seg.label}: ${seg.displayValue ?? seg.value}`"
                >
                    <div
                        class="h-full"
                        :class="seg.colorClass"
                        :style="{ width: `${pct(seg.value).toFixed(2)}%` }"
                    />
                </UTooltip>
            </div>

            <div class="mt-4 divide-y divide-neutral-100 dark:divide-neutral-900">
                <div
                    v-for="seg in segments"
                    :key="`row-${seg.id}`"
                    class="flex items-center justify-between gap-3 py-2 text-[13px] first:pt-0 last:pb-0"
                >
                    <div class="flex min-w-0 items-center gap-2">
                        <span class="h-2 w-2 shrink-0 rounded-full" :class="seg.colorClass" />
                        <span class="truncate text-neutral-700 dark:text-neutral-300">
                            {{ seg.label }}
                        </span>
                        <span
                            v-if="seg.detail"
                            class="text-neutral-500 tabular-nums dark:text-neutral-400"
                        >
                            {{ seg.detail }}
                        </span>
                    </div>
                    <div class="flex shrink-0 items-center gap-2.5 tabular-nums">
                        <span class="font-medium text-neutral-950 dark:text-white">
                            {{ seg.displayValue ?? seg.value }}
                        </span>
                        <span class="w-11 text-right text-neutral-500 dark:text-neutral-400">
                            {{ pct(seg.value).toFixed(0) }}%
                        </span>
                    </div>
                </div>
            </div>

            <p
                v-if="footnote"
                class="mt-auto border-t border-neutral-100 pt-3 text-[13px] text-neutral-500 tabular-nums dark:border-neutral-900 dark:text-neutral-400"
            >
                {{ footnote }}
            </p>
        </template>
    </section>
</template>
