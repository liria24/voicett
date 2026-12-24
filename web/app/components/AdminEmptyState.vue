<script setup lang="ts">
import type { HairlineFigureKind } from "~~/shared/types/hairline";

const props = withDefaults(
    defineProps<{
        description: string;
        paddingClass?: string;
        retryLabel?: string;
        retrying?: boolean;
        figure?: HairlineFigureKind;
        figureLabel?: string;
        surface?: "card" | "canvas";
    }>(),
    {
        paddingClass: "py-10",
        retryLabel: undefined,
        retrying: false,
        figure: undefined,
        figureLabel: undefined,
        surface: "card",
    },
);

const emit = defineEmits<{
    retry: [];
}>();
</script>

<template>
    <div
        v-if="props.figure || props.retryLabel"
        class="mx-auto flex max-w-sm flex-col items-center justify-center gap-3 text-center"
        :class="props.paddingClass"
    >
        <div v-if="props.figure" class="w-full max-w-42" aria-hidden="true">
            <ClientOnly>
                <AdminHairlineFigure
                    :kind="props.figure"
                    :label="props.figureLabel ?? props.description"
                    :surface="props.surface"
                />
                <template #fallback>
                    <div class="aspect-5/4 w-full" />
                </template>
            </ClientOnly>
        </div>

        <p class="text-[13px] text-neutral-500 dark:text-neutral-400">
            {{ props.description }}
        </p>

        <UButton
            v-if="props.retryLabel"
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
