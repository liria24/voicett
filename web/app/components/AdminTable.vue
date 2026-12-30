<script setup lang="ts">
const props = withDefaults(
    defineProps<{
        tableClass?: string;
        wrapperClass?: string;
        flush?: boolean;
    }>(),
    {
        tableClass: "",
        wrapperClass: "",
        flush: false,
    },
);
</script>

<template>
    <div class="@container overflow-x-auto" :class="props.wrapperClass">
        <table
            class="voicett-admin-table"
            :class="[props.flush ? 'voicett-admin-table--flush' : '', props.tableClass]"
        >
            <slot />
        </table>
    </div>
</template>
