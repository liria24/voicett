<script setup lang="ts">
import type { ChartKpiItem, ChartKpiTone } from "~~/shared/types/dashboard";

const props = withDefaults(
    defineProps<{
        items: readonly ChartKpiItem[];
        loading?: boolean;
        skeletonCount?: number;
        embedded?: boolean;
    }>(),
    {
        loading: false,
        skeletonCount: 0,
        embedded: false,
    },
);

const showSkeleton = computed(
    () => props.items.length === 0 && props.loading && props.skeletonCount > 0,
);

function valueToneClass(tone: ChartKpiTone | undefined): string {
    switch (tone) {
        case "error":
            return "text-rose-600 dark:text-rose-400";
        case "warn":
            return "text-amber-700 dark:text-amber-400";
        case "ok":
            return "text-emerald-700 dark:text-emerald-400";
        default:
            return "text-neutral-950 dark:text-white";
    }
}
</script>

<template>
    <div
        v-if="props.items.length > 0 || showSkeleton"
        class="flex flex-wrap items-baseline gap-x-6 gap-y-2.5 border-y border-neutral-100 py-2.5 dark:border-neutral-900"
        :class="props.embedded ? 'mb-2.5' : 'mb-3'"
        :aria-hidden="showSkeleton ? 'true' : undefined"
    >
        <template v-if="showSkeleton">
            <div
                v-for="idx in props.skeletonCount"
                :key="`sk-${idx}`"
                class="flex flex-col gap-1.5"
            >
                <USkeleton class="h-3 w-14 rounded-xs" />
                <USkeleton class="h-4.5 w-20 rounded-xs" />
            </div>
        </template>
        <template v-else>
            <div v-for="item in props.items" :key="item.id" class="flex min-w-0 flex-col gap-1">
                <span
                    class="text-micro text-trim whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                >
                    {{ item.label }}
                </span>
                <span
                    class="inline-flex items-baseline gap-1.5 whitespace-nowrap text-[15px]/5 font-semibold tracking-tight tabular-nums"
                    :class="valueToneClass(item.tone)"
                >
                    <span
                        v-if="item.dotColor"
                        class="size-1.5 shrink-0 self-center rounded-full"
                        :style="{ backgroundColor: item.dotColor }"
                        aria-hidden="true"
                    />
                    <span>{{ item.value }}</span>
                    <span
                        v-if="item.sub"
                        class="text-[12px]/4 font-normal text-neutral-500 dark:text-neutral-400"
                    >
                        {{ item.sub }}
                    </span>
                </span>
            </div>
        </template>
    </div>
</template>
