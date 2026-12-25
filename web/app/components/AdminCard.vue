<script setup lang="ts">
const props = withDefaults(
    defineProps<{
        title?: string;
        subtitle?: string;
        microSubtitle?: string;
        meta?: string;
        stackActionsBelowSm?: boolean;
        flushBody?: boolean;
    }>(),
    {
        title: undefined,
        subtitle: undefined,
        microSubtitle: undefined,
        meta: undefined,
        stackActionsBelowSm: false,
        flushBody: false,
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
        class="@container flex flex-col rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950"
        :class="props.flushBody ? 'overflow-hidden' : 'p-4 sm:p-5'"
    >
        <div
            v-if="hasHeader"
            class="mb-4 flex justify-between gap-3"
            :class="[
                hasActions
                    ? props.stackActionsBelowSm
                        ? 'flex-col items-stretch @sm:flex-row @sm:items-center'
                        : 'flex-wrap items-center'
                    : 'flex-wrap items-baseline',
                props.flushBody ? 'px-4 pt-4 sm:px-5 sm:pt-5' : '',
            ]"
        >
            <div
                class="flex min-w-0"
                :class="props.microSubtitle ? 'items-center gap-2.5' : 'items-baseline gap-2'"
            >
                <slot name="title">
                    <h2
                        v-if="props.title"
                        class="text-trim whitespace-nowrap text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                    >
                        {{ props.title }}
                    </h2>
                </slot>
                <span
                    v-if="props.microSubtitle"
                    class="text-micro text-trim whitespace-nowrap text-neutral-500 dark:text-neutral-400"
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

            <div
                v-if="hasActions"
                class="shrink-0"
                :class="props.stackActionsBelowSm ? '@sm:-my-1.5 @sm:-me-1.5' : '-my-1.5 -me-1.5'"
            >
                <slot name="actions" />
            </div>
            <span
                v-else-if="props.meta"
                class="shrink-0 whitespace-nowrap text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
            >
                {{ props.meta }}
            </span>
        </div>

        <slot />
    </section>
</template>
