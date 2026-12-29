<script setup lang="ts">
const props = withDefaults(
    defineProps<{
        cols?: 3 | 4;
        flush?: boolean;
    }>(),
    { cols: 4, flush: false },
);
</script>

<template>
    <div
        class="grid grid-cols-1 gap-px bg-neutral-200 dark:bg-neutral-800"
        :class="[
            props.cols === 3 ? 'sm:grid-cols-3' : 'sm:grid-cols-2 lg:grid-cols-4',
            props.flush
                ? 'border-b border-neutral-200 dark:border-neutral-800'
                : 'overflow-hidden rounded-xl border border-neutral-200 dark:border-neutral-800',
        ]"
    >
        <slot />
    </div>
</template>
