<script setup lang="ts" generic="T extends string">
export interface AdminTabItem<V extends string = string> {
    id: V;
    label: string;
    count?: number | string | null;
    dotClass?: string;
}

const props = withDefaults(
    defineProps<{
        modelValue: T;
        tabs: readonly AdminTabItem<T>[];
        label: string;
        idPrefix?: string;
        bodyClass?: string;
        minHeightClass?: string;
    }>(),
    {
        idPrefix: undefined,
        bodyClass: "p-4 sm:p-5",
        minHeightClass: "min-h-88",
    },
);

const emit = defineEmits<{
    "update:modelValue": [value: T];
}>();

const slots = useSlots();
const hasControls = computed(() => Boolean(slots.controls));
const tabRefs = new Map<T, HTMLButtonElement>();

function setTabRef(id: T, el: unknown): void {
    if (el instanceof HTMLButtonElement) {
        tabRefs.set(id, el);
    } else {
        tabRefs.delete(id);
    }
}

function onTabKeyDown(event: KeyboardEvent, idx: number): void {
    const list = props.tabs;
    if (list.length === 0) {
        return;
    }
    let nextIdx: number | null = null;
    if (event.key === "ArrowRight") {
        nextIdx = (idx + 1) % list.length;
    } else if (event.key === "ArrowLeft") {
        nextIdx = (idx - 1 + list.length) % list.length;
    } else if (event.key === "Home") {
        nextIdx = 0;
    } else if (event.key === "End") {
        nextIdx = list.length - 1;
    }
    if (nextIdx === null) {
        return;
    }
    event.preventDefault();
    const target = list[nextIdx];
    if (!target) {
        return;
    }
    emit("update:modelValue", target.id);
    tabRefs.get(target.id)?.focus();
}
</script>

<template>
    <section
        class="@container flex flex-col overflow-hidden rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950"
        :class="props.minHeightClass"
    >
        <div
            class="flex flex-col border-b border-neutral-200 @xl:flex-row @xl:items-stretch @xl:justify-between @xl:gap-3 @xl:ps-5 @xl:pe-3 dark:border-neutral-800"
        >
            <div
                role="tablist"
                :aria-label="props.label"
                class="no-scrollbar -mb-px flex items-stretch gap-5 overflow-x-auto px-4 @xl:border-b-0 @xl:px-0"
                :class="hasControls ? 'border-b border-neutral-200 dark:border-neutral-800' : ''"
            >
                <button
                    v-for="(tab, idx) in props.tabs"
                    :id="props.idPrefix ? `${props.idPrefix}-tab-${tab.id}` : undefined"
                    :key="tab.id"
                    :ref="(el) => setTabRef(tab.id, el)"
                    type="button"
                    role="tab"
                    :aria-selected="props.modelValue === tab.id"
                    :aria-controls="
                        props.idPrefix ? `${props.idPrefix}-panel-${tab.id}` : undefined
                    "
                    :tabindex="props.modelValue === tab.id ? 0 : -1"
                    class="inline-flex h-12 shrink-0 cursor-pointer items-center gap-1.5 border-b-2 text-[14px]/5 font-medium transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 @xl:h-14 dark:focus-visible:outline-white"
                    :class="
                        props.modelValue === tab.id
                            ? 'border-neutral-950 text-neutral-950 dark:border-white dark:text-white'
                            : 'border-transparent text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white'
                    "
                    @click="emit('update:modelValue', tab.id)"
                    @keydown="onTabKeyDown($event, idx)"
                >
                    <span
                        v-if="tab.dotClass"
                        class="size-1.5 shrink-0 rounded-full"
                        :class="tab.dotClass"
                        aria-hidden="true"
                    />
                    <span class="inline-flex items-baseline gap-1.5">
                        <span class="text-trim">{{ tab.label }}</span>
                        <span
                            v-if="tab.count !== undefined && tab.count !== null && tab.count !== ''"
                            class="text-trim text-[13px]/5 tabular-nums"
                            :class="
                                props.modelValue === tab.id
                                    ? 'text-neutral-600 dark:text-neutral-300'
                                    : 'text-neutral-500 dark:text-neutral-400'
                            "
                        >
                            {{ tab.count }}
                        </span>
                    </span>
                </button>
            </div>

            <div
                v-if="hasControls"
                class="flex shrink-0 flex-wrap items-center gap-2 px-4 py-3 @xl:px-0"
            >
                <slot name="controls" />
            </div>
        </div>

        <div
            :id="props.idPrefix ? `${props.idPrefix}-panel-${props.modelValue}` : undefined"
            :role="props.idPrefix ? 'tabpanel' : undefined"
            :aria-labelledby="
                props.idPrefix ? `${props.idPrefix}-tab-${props.modelValue}` : undefined
            "
            class="flex flex-1 flex-col"
            :class="props.bodyClass"
        >
            <slot />
        </div>
    </section>
</template>
