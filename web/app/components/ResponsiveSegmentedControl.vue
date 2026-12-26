<script setup lang="ts" generic="T extends string">
import type { SegmentedOption } from "~~/shared/types/dashboard";

const props = withDefaults(
    defineProps<{
        modelValue: T;
        options: readonly SegmentedOption<T>[];
        label: string;
        breakpoint?: "sm" | "md";
        icon?: string;
        selectClass?: string;
        disabled?: boolean;
    }>(),
    {
        breakpoint: "sm",
        icon: undefined,
        selectClass: "w-34",
        disabled: false,
    },
);

const emit = defineEmits<{
    "update:modelValue": [value: T];
    hover: [value: T];
}>();

interface SelectOptionItem {
    value: string;
    label: string;
}

const selectItems = computed<SelectOptionItem[]>(() =>
    props.options.map((opt) => ({
        value: opt.value,
        label: opt.label,
    })),
);

const currentSelectValue = computed<string>(() => props.modelValue);

const desktopClass = computed(() =>
    props.breakpoint === "md" ? "hidden md:block" : "hidden sm:block",
);
const mobileClass = computed(() => (props.breakpoint === "md" ? "md:hidden" : "sm:hidden"));
</script>

<template>
    <div :class="desktopClass">
        <SegmentedControl
            :model-value="props.modelValue"
            :options="props.options"
            :label="props.label"
            :disabled="props.disabled"
            @update:model-value="emit('update:modelValue', $event)"
            @hover="emit('hover', $event)"
        />
    </div>
    <div :class="mobileClass">
        <USelect
            :model-value="currentSelectValue"
            :items="selectItems"
            value-key="value"
            label-key="label"
            :icon="props.icon"
            :disabled="props.disabled"
            color="neutral"
            variant="outline"
            size="sm"
            :aria-label="props.label"
            :class="props.selectClass"
            @update:model-value="emit('update:modelValue', $event as T)"
        />
    </div>
</template>
