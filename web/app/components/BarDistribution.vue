<script setup lang="ts">
export interface DistributionSegment {
    id: string;
    label: string;
    value: number;
    displayValue?: string;
    detail?: string;
    colorClass: string;
}

const props = withDefaults(
    defineProps<{
        title: string;
        summary?: string;
        footnote?: string;
        segments: DistributionSegment[];
        flat?: boolean;
    }>(),
    {
        summary: undefined,
        footnote: undefined,
        flat: false,
    },
);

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
        class="flex flex-col bg-white p-5 sm:p-6 dark:bg-neutral-950"
        :class="props.flat ? '' : 'rounded-xl border border-neutral-200 dark:border-neutral-800'"
    >
        <div class="mb-4 flex items-baseline justify-between gap-2">
            <h2
                class="whitespace-nowrap text-[14px]/5 font-semibold tracking-[-0.01em] text-neutral-950 dark:text-white"
            >
                {{ title }}
            </h2>
            <span
                v-if="summary"
                class="shrink-0 font-mono whitespace-nowrap text-[12px]/5 text-neutral-500 tabular-nums dark:text-neutral-400"
            >
                {{ summary }}
            </span>
        </div>

        <div v-if="total <= 0" class="flex flex-1 items-center justify-center py-6">
            <AdminEmptyState description="No data." padding-class="p-0" />
        </div>

        <template v-else>
            <div
                class="flex h-2 w-full gap-0.5 overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
            >
                <UTooltip
                    v-for="(seg, idx) in segments"
                    :key="seg.id"
                    :text="`${seg.label}: ${seg.displayValue ?? seg.value} (${pct(seg.value).toFixed(0)}%)`"
                >
                    <div
                        class="voicett-anim-seg h-full"
                        :class="seg.colorClass"
                        :style="{ width: `${pct(seg.value).toFixed(2)}%`, '--d': `${idx * 45}ms` }"
                    />
                </UTooltip>
            </div>

            <div class="mt-4 divide-y divide-neutral-100 dark:divide-neutral-900">
                <div
                    v-for="seg in segments"
                    :key="`row-${seg.id}`"
                    class="flex items-center justify-between gap-3 py-2 text-[13px]/5 whitespace-nowrap first:pt-0 last:pb-0"
                >
                    <div class="flex min-w-0 items-center gap-2">
                        <span class="size-2 shrink-0 rounded-full" :class="seg.colorClass" />
                        <span class="truncate text-neutral-700 dark:text-neutral-300">
                            {{ seg.label }}
                        </span>
                        <span
                            v-if="seg.detail"
                            class="ms-1 font-mono text-[12px]/5 text-neutral-500 tabular-nums dark:text-neutral-400"
                        >
                            {{ seg.detail }}
                        </span>
                    </div>
                    <div
                        class="flex shrink-0 items-center gap-2.5 font-mono text-[12.5px]/5 tabular-nums"
                    >
                        <span class="font-medium text-neutral-950 dark:text-white">
                            {{ seg.displayValue ?? seg.value }}
                        </span>
                        <span class="w-10 text-right text-neutral-500 dark:text-neutral-400">
                            {{ pct(seg.value).toFixed(0) }}%
                        </span>
                    </div>
                </div>
            </div>

            <div v-if="footnote" class="mt-auto pt-4">
                <p
                    class="border-t border-neutral-100 pt-3 font-mono text-[12px]/4 text-neutral-500 tabular-nums dark:border-neutral-900 dark:text-neutral-400"
                >
                    {{ footnote }}
                </p>
            </div>
        </template>
    </section>
</template>
