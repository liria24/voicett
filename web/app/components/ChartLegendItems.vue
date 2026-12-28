<script setup lang="ts">
export interface ChartLegendItem {
    id: string;
    label: string;
    color: string;
    dashed?: boolean;
    fill?: boolean;
    detail?: string;
}

export interface ChartLegendBadge {
    label: string;
    dotColor: string;
}

const props = withDefaults(
    defineProps<{
        items: readonly ChartLegendItem[];
        variant: "line" | "bar";
        canToggle: boolean;
        hiddenIds: ReadonlySet<string>;
        isSoleVisible: (id: string) => boolean;
        extraBadge?: ChartLegendBadge | null;
        markerText?: string | null;
        markerPosition?: "start" | "end";
    }>(),
    {
        extraBadge: null,
        markerText: null,
        markerPosition: "end",
    },
);

const emit = defineEmits<{
    toggle: [id: string];
}>();
</script>

<template>
    <span
        v-if="props.markerText && props.markerPosition === 'start'"
        class="inline-flex items-center gap-1.5 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400"
    >
        <svg width="10" height="12" viewBox="0 0 10 12" aria-hidden="true">
            <line
                x1="5"
                y1="1"
                x2="5"
                y2="11"
                stroke="var(--chart-deploy)"
                stroke-width="1.25"
                stroke-dasharray="2.5 2"
            />
        </svg>
        <span class="text-trim">{{ props.markerText }}</span>
    </span>

    <component
        :is="canToggle ? 'button' : 'span'"
        v-for="item in items"
        :key="item.id"
        :type="canToggle ? 'button' : undefined"
        :aria-pressed="canToggle ? !hiddenIds.has(item.id) : undefined"
        :title="canToggle && isSoleVisible(item.id) ? 'Show all series' : undefined"
        :class="
            canToggle
                ? [
                      'touch-target inline-flex cursor-pointer items-center gap-1.5 whitespace-nowrap rounded-xs transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:hover:text-white dark:focus-visible:outline-white',
                      hiddenIds.has(item.id)
                          ? 'text-neutral-500 line-through dark:text-neutral-400'
                          : 'text-neutral-700 dark:text-neutral-300',
                  ]
                : 'inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400'
        "
        @click="canToggle ? emit('toggle', item.id) : undefined"
    >
        <svg
            v-if="variant === 'line'"
            width="14"
            height="8"
            viewBox="0 0 14 8"
            aria-hidden="true"
            :class="canToggle && hiddenIds.has(item.id) ? 'opacity-35' : ''"
        >
            <rect
                v-if="item.fill !== false"
                x="0"
                y="3"
                width="14"
                height="5"
                :fill="item.color"
                :fill-opacity="item.dashed ? 0.08 : 0.18"
            />
            <line
                x1="0"
                y1="3"
                x2="14"
                y2="3"
                :stroke="item.color"
                stroke-width="1.75"
                :stroke-dasharray="item.dashed ? '3 2' : undefined"
            />
        </svg>
        <span
            v-else
            class="size-2.5 shrink-0 rounded-[2px]"
            :class="canToggle && hiddenIds.has(item.id) ? 'opacity-35' : ''"
            :style="{ backgroundColor: item.color }"
            aria-hidden="true"
        />
        <span class="text-trim">{{ item.label }}</span>
        <span
            v-if="item.detail"
            class="text-trim font-medium tabular-nums text-neutral-700 dark:text-neutral-300"
        >
            {{ item.detail }}
        </span>
    </component>

    <span
        v-if="props.extraBadge"
        class="inline-flex items-center gap-1.5 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400"
    >
        <span
            class="size-1.5 shrink-0 rounded-full"
            :style="{ backgroundColor: props.extraBadge.dotColor }"
            aria-hidden="true"
        />
        <span class="text-trim">{{ props.extraBadge.label }}</span>
    </span>

    <span
        v-if="props.markerText && props.markerPosition === 'end'"
        class="inline-flex items-center gap-1.5 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400"
    >
        <svg width="10" height="12" viewBox="0 0 10 12" aria-hidden="true">
            <line
                x1="5"
                y1="1"
                x2="5"
                y2="11"
                stroke="var(--chart-deploy)"
                stroke-width="1.25"
                stroke-dasharray="2.5 2"
            />
        </svg>
        <span class="text-trim">{{ props.markerText }}</span>
    </span>
</template>
