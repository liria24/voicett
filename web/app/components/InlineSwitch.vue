<script setup lang="ts" generic="T extends string">
export interface InlineSwitchOption<V extends string = string> {
    value: V;
    label: string;
    count?: number | string | null;
}

const props = withDefaults(
    defineProps<{
        modelValue: T;
        options: readonly InlineSwitchOption<T>[];
        label: string;
        mono?: boolean;
    }>(),
    {
        mono: false,
    },
);

const emit = defineEmits<{
    "update:modelValue": [value: T];
}>();

function select(value: T): void {
    if (value !== props.modelValue) {
        emit("update:modelValue", value);
    }
}
</script>

<template>
    <div role="group" :aria-label="props.label" class="inline-flex shrink-0 items-baseline gap-3.5">
        <button
            v-for="opt in props.options"
            :key="opt.value"
            type="button"
            :aria-pressed="props.modelValue === opt.value"
            class="touch-target relative cursor-pointer whitespace-nowrap border-b-[1.5px] pb-1 text-[12.5px]/4 transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
            :class="[
                props.mono ? 'font-mono tabular-nums' : '',
                props.modelValue === opt.value
                    ? 'border-neutral-950 font-medium text-neutral-950 dark:border-white dark:text-white'
                    : 'border-transparent text-neutral-500 hover:text-neutral-900 dark:text-neutral-400 dark:hover:text-neutral-200',
            ]"
            @click="select(opt.value)"
        >
            <span>{{ opt.label }}</span>
            <span
                v-if="opt.count !== undefined && opt.count !== null && opt.count !== ''"
                class="ms-1 font-mono text-[11px] tabular-nums opacity-75"
            >
                {{ opt.count }}
            </span>
        </button>
    </div>
</template>
