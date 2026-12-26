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
        variant?: "pill" | "text";
        disabled?: boolean;
    }>(),
    {
        size: "sm",
        variant: "pill",
        disabled: false,
    },
);

const emit = defineEmits<{
    "update:modelValue": [value: T];
    hover: [value: T];
}>();

function handleValueChange(next: string | null): void {
    if (props.disabled || next === null || next === props.modelValue) {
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
        :disabled="props.disabled"
        :aria-label="props.label"
        :class="[
            props.variant === 'text'
                ? 'inline-flex items-center gap-2.5'
                : props.size === 'xs'
                  ? 'inline-flex h-6 items-center gap-0.5 rounded-md bg-neutral-100/80 p-0.5 ring-1 ring-inset ring-neutral-200/80 dark:bg-neutral-900/80 dark:ring-neutral-800'
                  : 'inline-flex h-8 items-center gap-0.5 rounded-lg bg-neutral-100 p-0.5 ring-1 ring-inset ring-neutral-200/80 dark:bg-neutral-900 dark:ring-neutral-800',
            props.disabled ? 'pointer-events-none opacity-60' : undefined,
        ]"
        @update:value="handleValueChange"
    >
        <UiSegmentedControlItem
            v-for="opt in props.options"
            :key="opt.value"
            :value="opt.value"
            :disabled="props.disabled"
            :class="
                props.variant === 'text'
                    ? 'touch-target relative inline-flex cursor-pointer items-center justify-center gap-1.5 rounded-xs text-[12px]/4 font-medium whitespace-nowrap tabular-nums text-neutral-500 transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-neutral-950 data-checked:font-semibold data-checked:text-neutral-950 dark:text-neutral-400 dark:hover:text-white dark:focus-visible:outline-white dark:data-checked:text-white'
                    : [
                          'inline-flex cursor-pointer items-center justify-center gap-1.5 font-medium whitespace-nowrap tabular-nums text-neutral-500 transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 data-checked:bg-white data-checked:text-neutral-950 data-checked:shadow-xs data-checked:ring-1 data-checked:ring-black/6 dark:text-neutral-400 dark:hover:text-neutral-200 dark:focus-visible:outline-white dark:data-checked:bg-neutral-800 dark:data-checked:text-white dark:data-checked:ring-white/10',
                          props.size === 'xs'
                              ? 'h-5 rounded-[4px] px-2 text-[11px]/4'
                              : 'h-7 rounded-[6px] px-2.5 text-[13px]/4',
                      ]
            "
            @pointerenter="emit('hover', opt.value)"
            @focus="emit('hover', opt.value)"
        >
            <span
                v-if="opt.dotClass"
                class="size-1.5 shrink-0 rounded-full"
                :class="opt.dotClass"
                aria-hidden="true"
            />
            <span class="text-trim">{{ opt.label }}</span>
            <span
                v-if="opt.count !== undefined && opt.count !== null && opt.count !== ''"
                class="text-trim text-[11px]/4 tabular-nums text-neutral-400 dark:text-neutral-500"
            >
                {{ opt.count }}
            </span>
            <span
                v-if="props.variant === 'text' && props.modelValue === opt.value"
                aria-hidden="true"
                class="pointer-events-none absolute inset-x-0 -bottom-1.5 h-[1.5px] rounded-full bg-neutral-950 dark:bg-white"
            />
        </UiSegmentedControlItem>
    </UiSegmentedControl>
</template>
