<script setup lang="ts">
import type { Figure } from "@lucasmarkes/hairline";
import type { HairlineFigureKind } from "~~/shared/types/hairline";

const props = withDefaults(
    defineProps<{
        kind: HairlineFigureKind;
        label?: string;
        surface?: "card" | "canvas";
    }>(),
    {
        label: undefined,
        surface: "card",
    },
);

const element = useTemplateRef<HTMLDivElement>("element");
let instance: Figure | undefined;
let disposed = false;
let mountSeq = 0;

async function mountFigure(): Promise<void> {
    const seq = ++mountSeq;
    const { createHairlineFigure } = await import("~/utils/hairline-figures.client");
    if (disposed || seq !== mountSeq || !element.value) {
        return;
    }
    instance?.destroy();
    instance = createHairlineFigure(props.kind, element.value, {
        intensity: 0.5,
        play: true,
        theme: "auto",
        label: props.label,
    });
}

onMounted(() => {
    void mountFigure();
});

watch(
    () => props.kind,
    () => {
        if (!disposed && element.value) {
            void mountFigure();
        }
    },
);

watch(
    () => props.label,
    (nextLabel) => {
        instance?.update({ label: nextLabel });
    },
);

onBeforeUnmount(() => {
    disposed = true;
    mountSeq++;
    instance?.destroy();
    instance = undefined;
});
</script>

<template>
    <div
        ref="element"
        class="voicett-hairline aspect-5/4 w-full"
        :class="props.surface === 'canvas' ? 'voicett-hairline-canvas' : undefined"
    />
</template>
