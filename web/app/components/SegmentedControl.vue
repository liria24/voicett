<script setup lang="ts" generic="T extends string">
import type { SegmentedOption } from "~~/shared/types/dashboard";

export type { SegmentedOption };

const props = defineProps<{
    modelValue: T;
    options: readonly SegmentedOption<T>[];
    label: string;
}>();

const emit = defineEmits<{
    "update:modelValue": [value: T];
    hover: [value: T];
}>();
</script>

<template>
    <div
        role="group"
        :aria-label="props.label"
        class="inline-flex h-8 items-center gap-0.5 rounded-lg bg-neutral-100 p-0.5 ring-1 ring-inset ring-neutral-200/80 dark:bg-neutral-900 dark:ring-neutral-800"
    >
        <button
            v-for="opt in props.options"
            :key="opt.value"
            type="button"
            :aria-pressed="props.modelValue === opt.value"
            class="inline-flex h-7 cursor-pointer items-center justify-center rounded-[6px] px-2.5 text-[13px]/4 font-medium whitespace-nowrap tabular-nums transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
            :class="
                props.modelValue === opt.value
                    ? 'bg-white text-neutral-950 shadow-xs ring-1 ring-black/6 dark:bg-neutral-800 dark:text-white dark:ring-white/10'
                    : 'text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-neutral-200'
            "
            @pointerenter="emit('hover', opt.value)"
            @focus="emit('hover', opt.value)"
            @click="emit('update:modelValue', opt.value)"
        >
            <span class="text-trim">{{ opt.label }}</span>
        </button>
    </div>
</template>
