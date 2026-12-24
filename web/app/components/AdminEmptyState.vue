<script setup lang="ts">
const props = withDefaults(
    defineProps<{
        description: string;
        paddingClass?: string;
        retryLabel?: string;
        retrying?: boolean;
    }>(),
    {
        paddingClass: "py-10",
        retryLabel: undefined,
        retrying: false,
    },
);

const emit = defineEmits<{
    retry: [];
}>();
</script>

<template>
    <div
        v-if="props.retryLabel"
        class="flex flex-col items-center justify-center gap-3"
        :class="props.paddingClass"
    >
        <UEmpty
            variant="naked"
            :description="props.description"
            :ui="{
                root: 'p-0',
                description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
            }"
        />
        <UButton
            color="neutral"
            variant="outline"
            size="sm"
            icon="i-ph-arrows-clockwise"
            :label="props.retryLabel"
            :loading="props.retrying"
            class="bg-white dark:bg-neutral-950"
            @click="emit('retry')"
        />
    </div>
    <UEmpty
        v-else
        variant="naked"
        :description="props.description"
        :ui="{
            root: props.paddingClass,
            description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
        }"
    />
</template>
