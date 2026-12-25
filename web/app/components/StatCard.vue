<script setup lang="ts">
const props = defineProps<{
    label: string;
    value: string;
    detail?: string;
    meta?: string;
    statusDot?: "online" | "warn" | "error" | "idle";
    tickRatio?: number;
    to?: string;
}>();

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
    <NuxtLink
        v-if="to"
        :to="to"
        class="group block bg-neutral-50/70 p-4 transition-colors hover:bg-neutral-100/80 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 sm:p-5 dark:bg-neutral-900/50 dark:hover:bg-neutral-900 dark:focus-visible:outline-white"
    >
        <div class="flex items-baseline justify-between gap-2">
            <p class="text-micro min-w-0 truncate text-neutral-500 dark:text-neutral-400">
                {{ label }}
            </p>
            <span
                v-if="meta"
                class="shrink-0 whitespace-nowrap text-[12px]/4 text-neutral-500 tabular-nums dark:text-neutral-400"
            >
                {{ meta }}
            </span>
        </div>

        <div class="mt-3.5 flex items-center gap-2">
            <span
                v-if="statusDot"
                class="size-2 shrink-0 rounded-full"
                :class="{
                    'bg-emerald-500': statusDot === 'online',
                    'bg-amber-500': statusDot === 'warn',
                    'bg-rose-500': statusDot === 'error',
                    'bg-neutral-400 dark:bg-neutral-600': statusDot === 'idle',
                }"
            />
            <p
                class="text-trim text-[22px] font-semibold leading-none tracking-tight text-neutral-950 tabular-nums dark:text-white"
            >
                {{ value }}
            </p>
        </div>

        <div
            v-if="ticks"
            class="mt-3.5 flex h-5 items-center gap-0.5"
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
            class="mt-3.5 min-h-5 truncate text-[13px]/5 text-neutral-500 tabular-nums dark:text-neutral-400"
            :title="detail"
        >
            {{ detail || "\u00A0" }}
        </p>
    </NuxtLink>

    <div v-else class="bg-neutral-50/70 p-4 sm:p-5 dark:bg-neutral-900/50">
        <div class="flex items-baseline justify-between gap-2">
            <p class="text-micro min-w-0 truncate text-neutral-500 dark:text-neutral-400">
                {{ label }}
            </p>
            <span
                v-if="meta"
                class="shrink-0 whitespace-nowrap text-[12px]/4 text-neutral-500 tabular-nums dark:text-neutral-400"
            >
                {{ meta }}
            </span>
        </div>

        <div class="mt-3.5 flex items-center gap-2">
            <span
                v-if="statusDot"
                class="size-2 shrink-0 rounded-full"
                :class="{
                    'bg-emerald-500': statusDot === 'online',
                    'bg-amber-500': statusDot === 'warn',
                    'bg-rose-500': statusDot === 'error',
                    'bg-neutral-400 dark:bg-neutral-600': statusDot === 'idle',
                }"
            />
            <p
                class="text-trim text-[22px] font-semibold leading-none tracking-tight text-neutral-950 tabular-nums dark:text-white"
            >
                {{ value }}
            </p>
        </div>

        <div
            v-if="ticks"
            class="mt-3.5 flex h-5 items-center gap-0.5"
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
            class="mt-3.5 min-h-5 truncate text-[13px]/5 text-neutral-500 tabular-nums dark:text-neutral-400"
            :title="detail"
        >
            {{ detail || "\u00A0" }}
        </p>
    </div>
</template>
