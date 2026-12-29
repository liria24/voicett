<script setup lang="ts" generic="T extends string">
import { Tabs, TabsList, TabsPanel, TabsTab } from "@ui-sdk/vue/tabs";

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
        flush?: boolean;
    }>(),
    {
        idPrefix: undefined,
        bodyClass: "p-4 sm:p-5",
        minHeightClass: "min-h-88",
        flush: false,
    },
);

const emit = defineEmits<{
    "update:modelValue": [value: T];
}>();

const slots = useSlots();
const hasControls = computed(() => Boolean(slots.controls));

function handleValueChange(next: string | null): void {
    if (next === null || next === props.modelValue) {
        return;
    }
    const matched = props.tabs.find((tab) => tab.id === next);
    if (matched) {
        emit("update:modelValue", matched.id);
    }
}
</script>

<template>
    <Tabs
        :value="props.modelValue"
        class="@container flex flex-col bg-white dark:bg-neutral-950"
        :class="[
            props.flush
                ? 'flex-1'
                : 'overflow-hidden rounded-xl border border-neutral-200 dark:border-neutral-800',
            props.minHeightClass,
        ]"
        @update:value="handleValueChange"
    >
        <div
            class="flex flex-col border-b border-neutral-200 @xl:flex-row @xl:items-stretch @xl:justify-between @xl:gap-3 dark:border-neutral-800"
            :class="props.flush ? '@xl:ps-6 @xl:pe-3' : '@xl:ps-5 @xl:pe-3'"
        >
            <TabsList
                :aria-label="props.label"
                class="no-scrollbar -mb-px flex items-stretch gap-5 overflow-x-auto px-4 @xl:border-b-0 @xl:px-0"
                :class="hasControls ? 'border-b border-neutral-200 dark:border-neutral-800' : ''"
            >
                <TabsTab
                    v-for="tab in props.tabs"
                    :id="props.idPrefix ? `${props.idPrefix}-tab-${tab.id}` : undefined"
                    :key="tab.id"
                    :value="tab.id"
                    class="inline-flex h-12 shrink-0 scroll-mx-4 cursor-pointer items-center gap-1.5 border-b-2 border-transparent text-[14px]/5 font-medium text-neutral-500 transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 data-selected:border-neutral-950 data-selected:text-neutral-950 @xl:h-14 dark:text-neutral-400 dark:hover:text-white dark:focus-visible:outline-white dark:data-selected:border-white dark:data-selected:text-white"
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
                </TabsTab>
            </TabsList>

            <div
                v-if="hasControls"
                class="flex shrink-0 flex-wrap items-center gap-2 px-4 py-3 @xl:px-0"
            >
                <slot name="controls" />
            </div>
        </div>

        <TabsPanel
            v-for="tab in props.tabs"
            :id="props.idPrefix ? `${props.idPrefix}-panel-${tab.id}` : undefined"
            :key="tab.id"
            :value="tab.id"
            class="flex flex-1 flex-col"
            :class="props.bodyClass"
        >
            <slot v-if="props.modelValue === tab.id" />
        </TabsPanel>
    </Tabs>
</template>
