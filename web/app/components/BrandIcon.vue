<script setup lang="ts">
const props = withDefaults(
    defineProps<{
        size?: "xs" | "sm" | "md" | "lg";
        alt?: string;
    }>(),
    {
        size: "sm",
        alt: "",
    },
);

const appConfig = useAppConfig();

const iconSrc = computed(() => appConfig.brand?.icon ?? "/icon-96.webp");

const pxSize = computed(() => {
    switch (props.size) {
        case "xs":
            return 20;
        case "md":
            return 28;
        case "lg":
            return 36;
        default:
            return 24;
    }
});

const sizeClass = computed(() => {
    switch (props.size) {
        case "xs":
            return "h-5 w-5 rounded";
        case "md":
            return "h-7 w-7 rounded-lg";
        case "lg":
            return "h-9 w-9 rounded-xl";
        default:
            return "h-6 w-6 rounded-md";
    }
});
</script>

<template>
    <img
        :src="iconSrc"
        :alt="props.alt"
        :width="pxSize"
        :height="pxSize"
        :aria-hidden="props.alt ? undefined : 'true'"
        class="shrink-0 select-none overflow-hidden object-contain"
        :class="sizeClass"
        decoding="async"
    />
</template>
