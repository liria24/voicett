<script setup lang="ts">
const props = withDefaults(
    defineProps<{
        cols?: 3 | 4;
    }>(),
    { cols: 4 },
);
</script>

<template>
    <div
        class="grid grid-cols-1 gap-px overflow-hidden rounded-xl border border-neutral-200 bg-neutral-200 dark:border-neutral-800 dark:bg-neutral-800"
        :class="props.cols === 3 ? 'sm:grid-cols-3' : 'sm:grid-cols-2 lg:grid-cols-4'"
    >
        <slot />
    </div>
</template>
