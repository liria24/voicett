<script setup lang="ts">
export type AdminFlushBannerTone = "error" | "success" | "warning" | "info";

const props = withDefaults(
    defineProps<{
        tone?: AdminFlushBannerTone;
        icon?: string;
        spinIcon?: boolean;
        title?: string;
        description?: string;
        role?: "alert" | "status";
    }>(),
    {
        tone: "info",
        icon: undefined,
        spinIcon: false,
        title: undefined,
        description: undefined,
        role: undefined,
    },
);

const slots = useSlots();
const hasActions = computed(() => Boolean(slots.actions));

const resolvedRole = computed<"alert" | "status">(() => {
    if (props.role) {
        return props.role;
    }
    return props.tone === "error" ? "alert" : "status";
});

const resolvedIcon = computed(() => {
    if (props.icon) {
        return props.icon;
    }
    switch (props.tone) {
        case "error":
            return "i-ph-warning-circle";
        case "success":
            return "i-ph-check-circle";
        case "warning":
            return "i-ph-warning";
        default:
            return "i-ph-info";
    }
});

const iconToneClass = computed(() => {
    switch (props.tone) {
        case "error":
            return "text-rose-600 dark:text-rose-400";
        case "success":
            return "text-emerald-600 dark:text-emerald-400";
        case "warning":
            return "text-amber-600 dark:text-amber-400";
        default:
            return "text-neutral-500 dark:text-neutral-400";
    }
});
</script>

<template>
    <div
        :role="resolvedRole"
        class="flex border-b border-neutral-200 bg-neutral-50/70 px-4 py-3 text-[13px]/5 text-neutral-900 sm:px-6 dark:border-neutral-800 dark:bg-neutral-900/50 dark:text-neutral-100"
        :class="hasActions ? 'flex-wrap items-center justify-between gap-3' : 'items-start gap-3'"
    >
        <div :class="hasActions ? 'flex min-w-0 items-start gap-2.5' : 'contents'">
            <UIcon
                :name="resolvedIcon"
                class="mt-0.5 size-4 shrink-0"
                :class="[iconToneClass, spinIcon ? 'animate-spin' : '']"
            />
            <div v-if="title || $slots.default" class="min-w-0 flex-1">
                <p v-if="title" class="font-medium text-neutral-950 dark:text-white">
                    {{ title }}
                </p>
                <p
                    v-if="description"
                    :class="
                        title ? 'text-[12px]/4 text-neutral-600 dark:text-neutral-400' : 'min-w-0'
                    "
                >
                    {{ description }}
                </p>
                <slot />
            </div>
            <span v-else-if="description" class="min-w-0 flex-1">{{ description }}</span>
        </div>

        <div v-if="hasActions" class="flex shrink-0 items-center gap-2">
            <slot name="actions" />
        </div>
    </div>
</template>
