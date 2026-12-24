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
    <UFieldGroup role="group" :aria-label="props.label" size="sm">
        <UButton
            v-for="opt in props.options"
            :key="opt.value"
            :label="opt.label"
            color="neutral"
            :variant="props.modelValue === opt.value ? 'solid' : 'outline'"
            size="sm"
            :aria-pressed="props.modelValue === opt.value"
            class="tabular-nums"
            :class="
                props.modelValue === opt.value
                    ? ''
                    : 'bg-white text-neutral-500 hover:text-neutral-950 dark:bg-neutral-950 dark:text-neutral-400 dark:hover:text-white'
            "
            @pointerenter="emit('hover', opt.value)"
            @focus="emit('hover', opt.value)"
            @click="emit('update:modelValue', opt.value)"
        />
    </UFieldGroup>
</template>
