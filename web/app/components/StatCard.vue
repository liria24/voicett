<script setup lang="ts">
import { NuxtLink } from "#components";

const props = defineProps<{
    label: string;
    value: string;
    unit?: string;
    detail?: string;
    meta?: string;
    metaTone?: "default" | "ok" | "warn" | "error";
    statusDot?: "online" | "warn" | "error" | "idle";
    tickRatio?: number;
    to?: string;
}>();

const slots = useSlots();
const hasFooterSlot = computed(() => Boolean(slots.footer));

const metaColorClass = computed(() => {
    switch (props.metaTone) {
        case "ok":
            return "text-emerald-600 dark:text-emerald-400";
        case "warn":
            return "text-amber-600 dark:text-amber-400";
        case "error":
            return "text-rose-600 dark:text-rose-400";
        default:
            return "text-neutral-500 dark:text-neutral-400";
    }
});

const TICK_COUNT = 24;

const ticks = computed<readonly { on: boolean; tall: boolean }[] | null>(() => {
    const ratio = props.tickRatio;
    if (typeof ratio !== "number" || !Number.isFinite(ratio)) {
        return null;
    }
    const clamped = Math.max(0, Math.min(1, ratio));
    const activeCount = Math.round(clamped * TICK_COUNT);
    return Array.from({ length: TICK_COUNT }, (_, idx) => ({
        on: idx < activeCount,
        tall: idx % 6 === 0,
    }));
});
</script>

<template>
    <component
        :is="to ? NuxtLink : 'div'"
        :to="to || undefined"
        class="bg-white p-5 sm:p-6 dark:bg-neutral-950"
        :class="
            to
                ? 'group block transition-colors hover:bg-neutral-50/80 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:hover:bg-neutral-900/60 dark:focus-visible:outline-white'
                : ''
        "
    >
        <div class="flex items-baseline justify-between gap-2">
            <p
                class="min-w-0 truncate text-[12.5px]/4 font-medium text-neutral-500 dark:text-neutral-400"
            >
                {{ label }}
            </p>
            <span
                v-if="meta"
                class="shrink-0 font-mono whitespace-nowrap text-[12px]/4 tabular-nums"
                :class="metaColorClass"
            >
                {{ meta }}
            </span>
        </div>

        <div class="mt-3 flex items-baseline gap-2.5">
            <span
                v-if="statusDot"
                class="size-2 shrink-0 self-center rounded-full"
                :class="{
                    'bg-emerald-500': statusDot === 'online',
                    'bg-amber-500': statusDot === 'warn',
                    'bg-rose-500': statusDot === 'error',
                    'bg-neutral-400 dark:bg-neutral-600': statusDot === 'idle',
                }"
            />
            <p
                class="text-trim text-[24px] font-semibold leading-none tracking-tight text-neutral-950 tabular-nums dark:text-white"
            >
                {{ value }}
            </p>
            <span v-if="unit" class="truncate text-[13px]/4 text-neutral-500 dark:text-neutral-400">
                {{ unit }}
            </span>
        </div>

        <div v-if="hasFooterSlot" class="mt-3.5">
            <slot name="footer" />
        </div>
        <div
            v-else-if="ticks"
            class="mt-3 flex h-4 items-center gap-0.5"
            :title="detail"
            :aria-label="detail"
            role="img"
        >
            <span
                v-for="(tick, idx) in ticks"
                :key="idx"
                class="block w-[2.5px] rounded-[1px]"
                :class="[
                    tick.tall ? 'h-3' : 'h-2',
                    tick.on
                        ? 'bg-neutral-900 dark:bg-neutral-100'
                        : 'bg-neutral-200 dark:bg-neutral-800',
                ]"
            />
        </div>
        <p
            v-else
            class="mt-3 min-h-4 truncate font-mono text-[12px]/4 text-neutral-500 tabular-nums dark:text-neutral-400"
            :title="detail"
        >
            {{ detail || "\u00A0" }}
        </p>
    </component>
</template>
