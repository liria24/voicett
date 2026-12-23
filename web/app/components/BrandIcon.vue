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

const iconSrc = computed(() => appConfig.brand?.icon ?? "/icon.png");

const sizeClass = computed(() => {
    switch (props.size) {
        case "xs":
            return "h-5 w-5";
        case "md":
            return "h-7 w-7";
        case "lg":
            return "h-9 w-9";
        default:
            return "h-6 w-6";
    }
});
</script>

<template>
    <img
        :src="iconSrc"
        :alt="props.alt"
        :aria-hidden="props.alt ? undefined : 'true'"
        class="shrink-0 select-none object-contain"
        :class="sizeClass"
        decoding="async"
    />
</template>
