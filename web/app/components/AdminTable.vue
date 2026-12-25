<script setup lang="ts">
const props = withDefaults(
    defineProps<{
        tableClass?: string;
    }>(),
    {
        tableClass: "",
    },
);
</script>

<template>
    <div class="overflow-x-auto">
        <table class="voicett-admin-table" :class="props.tableClass">
            <slot />
        </table>
    </div>
</template>
