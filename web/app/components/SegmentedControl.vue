<script setup lang="ts" generic="T extends string">
import {
    SegmentedControl as UiSegmentedControl,
    SegmentedControlItem as UiSegmentedControlItem,
} from "@ui-sdk/vue/segmented-control";
import type { SegmentedOption } from "~~/shared/types/dashboard";

export type { SegmentedOption };

const props = withDefaults(
    defineProps<{
        modelValue: T;
        options: readonly SegmentedOption<T>[];
        label: string;
        size?: "sm" | "xs";
    }>(),
    {
        size: "sm",
    },
);

const emit = defineEmits<{
    "update:modelValue": [value: T];
    hover: [value: T];
}>();

function handleValueChange(next: string | null): void {
    if (next === null || next === props.modelValue) {
        return;
    }
    const matched = props.options.find((opt) => opt.value === next);
    if (matched) {
        emit("update:modelValue", matched.value);
    }
}
</script>

<template>
    <UiSegmentedControl
        :value="props.modelValue"
        :aria-label="props.label"
        class="inline-flex items-center gap-0.5 ring-1 ring-inset ring-neutral-200/80 dark:ring-neutral-800"
        :class="
            props.size === 'xs'
                ? 'h-6 rounded-md bg-neutral-100/80 p-0.5 dark:bg-neutral-900/80'
                : 'h-8 rounded-lg bg-neutral-100 p-0.5 dark:bg-neutral-900'
        "
        @update:value="handleValueChange"
    >
        <UiSegmentedControlItem
            v-for="opt in props.options"
            :key="opt.value"
            :value="opt.value"
            class="inline-flex cursor-pointer items-center justify-center font-medium whitespace-nowrap tabular-nums text-neutral-500 transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 data-checked:bg-white data-checked:text-neutral-950 data-checked:shadow-xs data-checked:ring-1 data-checked:ring-black/6 dark:text-neutral-400 dark:hover:text-neutral-200 dark:focus-visible:outline-white dark:data-checked:bg-neutral-800 dark:data-checked:text-white dark:data-checked:ring-white/10"
            :class="
                props.size === 'xs'
                    ? 'h-5 rounded-[4px] px-2 text-[11px]/4'
                    : 'h-7 rounded-[6px] px-2.5 text-[13px]/4'
            "
            @pointerenter="emit('hover', opt.value)"
            @focus="emit('hover', opt.value)"
        >
            <span class="text-trim">{{ opt.label }}</span>
        </UiSegmentedControlItem>
    </UiSegmentedControl>
</template>
