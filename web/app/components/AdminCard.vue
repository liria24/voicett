<script setup lang="ts">
const props = withDefaults(
    defineProps<{
        title?: string;
        subtitle?: string;
        microSubtitle?: string;
        meta?: string;
        stackActionsBelowSm?: boolean;
        flat?: boolean;
    }>(),
    {
        title: undefined,
        subtitle: undefined,
        microSubtitle: undefined,
        meta: undefined,
        stackActionsBelowSm: false,
        flat: false,
    },
);

const slots = useSlots();
const hasHeader = computed(() =>
    Boolean(
        props.title ||
        props.subtitle ||
        props.microSubtitle ||
        props.meta ||
        slots.title ||
        slots.actions,
    ),
);
const hasActions = computed(() => Boolean(slots.actions));
</script>

<template>
    <section
        class="@container flex flex-col bg-white p-5 sm:p-6 dark:bg-neutral-950"
        :class="props.flat ? '' : 'rounded-xl border border-neutral-200 dark:border-neutral-800'"
    >
        <div
            v-if="hasHeader"
            class="mb-4 flex justify-between gap-3"
            :class="
                hasActions
                    ? props.stackActionsBelowSm
                        ? 'flex-col items-stretch @sm:flex-row @sm:items-baseline'
                        : 'flex-wrap items-baseline'
                    : 'flex-wrap items-baseline'
            "
        >
            <div class="flex min-w-0 items-baseline gap-2.5">
                <slot name="title">
                    <h2
                        v-if="props.title"
                        class="whitespace-nowrap text-[14px]/5 font-semibold tracking-[-0.01em] text-neutral-950 dark:text-white"
                    >
                        {{ props.title }}
                    </h2>
                </slot>
                <span
                    v-if="props.microSubtitle"
                    class="font-mono whitespace-nowrap text-[12px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    {{ props.microSubtitle }}
                </span>
                <span
                    v-else-if="props.subtitle"
                    class="whitespace-nowrap text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    {{ props.subtitle }}
                </span>
            </div>

            <div v-if="hasActions" class="shrink-0">
                <slot name="actions" />
            </div>
            <span
                v-else-if="props.meta"
                class="shrink-0 font-mono whitespace-nowrap text-[12px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
            >
                {{ props.meta }}
            </span>
        </div>

        <slot />
    </section>
</template>
