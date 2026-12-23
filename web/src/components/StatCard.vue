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
        <div class="flex items-start justify-between gap-3">
            <div class="min-w-0">
                <p class="text-xs font-medium text-slate-500 dark:text-slate-400">
                    {{ label }}
                </p>
                <p class="mt-1.5 truncate text-2xl font-bold tracking-tight tabular-nums">
                    {{ value }}
                </p>
                <p v-if="subtext" class="mt-1 text-xs text-slate-500 dark:text-slate-400">
                    {{ subtext }}
                </p>
            </div>
            <div class="flex flex-col items-end gap-1.5">
                <span
                    v-if="icon"
                    class="flex h-9 w-9 items-center justify-center rounded-lg bg-slate-100 text-slate-600 dark:bg-slate-800 dark:text-slate-300"
                >
                    <UIcon :name="icon" class="h-4 w-4" />
                </span>
                <UBadge
                    v-if="badgeLabel"
                    :color="badgeColor ?? 'neutral'"
                    variant="subtle"
                    size="xs"
                >
                    {{ badgeLabel }}
                </UBadge>
            </div>
        </div>
    </UCard>
</template>
