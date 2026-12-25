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

const slots = useSlots();
const hasCustomLayout = computed(() => Boolean(props.figure || props.retryLabel || slots.actions));
</script>

<template>
    <div
        v-if="hasCustomLayout"
        class="mx-auto flex w-full max-w-sm flex-1 flex-col items-center justify-center gap-3 text-center"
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

        <p class="text-[13px]/5 text-pretty text-neutral-500 dark:text-neutral-400">
            {{ props.description }}
        </p>

        <div v-if="props.retryLabel || $slots.actions" class="flex flex-wrap justify-center gap-2">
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
            <slot name="actions" />
        </div>
    </div>
    <UEmpty
        v-else
        variant="naked"
        :description="props.description"
        :ui="{
            root: ['flex-1 justify-center p-0 sm:p-0 lg:p-0', props.paddingClass],
            description: 'text-[13px]/5 text-pretty text-neutral-500 dark:text-neutral-400',
        }"
    />
</template>
