<script setup lang="ts" generic="T extends string">
import { computed } from "vue";
import type { SegmentedOption } from "./SegmentedControl.vue";

const props = withDefaults(
    defineProps<{
        modelValue: T;
        options: readonly SegmentedOption<T>[];
        label: string;
        breakpoint?: "sm" | "md";
        icon?: string;
        selectClass?: string;
    }>(),
    {
        breakpoint: "sm",
        icon: undefined,
        selectClass: "w-[136px] bg-white dark:bg-neutral-950",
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
            color="neutral"
            variant="outline"
            size="sm"
            :aria-label="props.label"
            :class="props.selectClass"
            @update:model-value="emit('update:modelValue', $event as T)"
        />
    </div>
</template>
