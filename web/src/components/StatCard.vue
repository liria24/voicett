<script setup lang="ts">
defineProps<{
    label: string;
    value: string;
    subtext?: string;
    icon?: string;
    badgeLabel?: string;
    badgeColor?: "primary" | "neutral" | "success" | "info" | "warning" | "error";
}>();
</script>

<template>
    <UCard>
        <div class="flex items-start justify-between gap-2">
            <p class="text-xs font-medium text-slate-500 dark:text-slate-400">
                {{ label }}
            </p>
            <span
                v-if="icon"
                class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-slate-100 text-slate-600 dark:bg-slate-800 dark:text-slate-300"
            >
                <UIcon :name="icon" class="h-4 w-4" />
            </span>
        </div>

        <div class="mt-1.5 flex flex-wrap items-center gap-2">
            <p class="text-2xl font-bold tracking-tight tabular-nums">
                {{ value }}
            </p>
            <UBadge
                v-if="badgeLabel"
                :color="badgeColor ?? 'neutral'"
                variant="subtle"
                size="xs"
                class="whitespace-nowrap"
            >
                {{ badgeLabel }}
            </UBadge>
        </div>

        <p v-if="subtext" class="mt-1.5 text-xs text-slate-500 dark:text-slate-400">
            {{ subtext }}
        </p>
    </UCard>
</template>
