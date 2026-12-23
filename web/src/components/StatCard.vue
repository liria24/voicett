<script setup lang="ts">
defineProps<{
    label: string;
    value: string;
    detail?: string;
    meta?: string;
    statusDot?: "online" | "warn" | "error" | "idle";
}>();
</script>

<template>
    <div class="bg-white p-5 dark:bg-neutral-950">
        <div class="flex items-baseline justify-between gap-2">
            <p class="text-[13px] font-medium text-neutral-500 dark:text-neutral-400">
                {{ label }}
            </p>
            <span
                v-if="meta"
                class="text-[13px] text-neutral-500 tabular-nums dark:text-neutral-400"
            >
                {{ meta }}
            </span>
        </div>

        <div class="mt-2.5 flex items-center gap-2">
            <span
                v-if="statusDot"
                class="h-2 w-2 shrink-0 rounded-full"
                :class="{
                    'bg-emerald-500': statusDot === 'online',
                    'bg-amber-500': statusDot === 'warn',
                    'bg-rose-500': statusDot === 'error',
                    'bg-neutral-400 dark:bg-neutral-600': statusDot === 'idle',
                }"
            />
            <p
                class="text-[22px] font-semibold leading-none tracking-[-0.025em] text-neutral-950 tabular-nums dark:text-white"
            >
                {{ value }}
            </p>
        </div>

        <p
            class="mt-2.5 min-h-[19.5px] truncate text-[13px] text-neutral-500 tabular-nums dark:text-neutral-400"
            :title="detail"
        >
            {{ detail || "\u00A0" }}
        </p>
    </div>
</template>
