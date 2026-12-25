<script setup lang="ts">
export interface CommandPaletteItem {
    id: string;
    label: string;
    group: string;
    icon: string;
    to: string;
    keywords?: string;
    external?: boolean;
}

const props = defineProps<{
    open: boolean;
    items: readonly CommandPaletteItem[];
}>();

const emit = defineEmits<{
    "update:open": [value: boolean];
}>();

const router = useRouter();
const query = ref("");
const activeIndex = ref(0);
const inputElRef = ref<HTMLElement | null>(null);

const filteredItems = computed<readonly CommandPaletteItem[]>(() => {
    const q = query.value.trim().toLowerCase();
    if (!q) {
        return props.items;
    }
    return props.items.filter((item) => {
        const haystack = `${item.label} ${item.group} ${item.keywords ?? ""}`.toLowerCase();
        return haystack.includes(q);
    });
});

watch(
    () => props.open,
    (isOpen) => {
        if (isOpen) {
            query.value = "";
            activeIndex.value = 0;
            void nextTick(() => {
                const input = inputElRef.value?.querySelector("input");
                input?.focus();
            });
        }
    },
);

watch(filteredItems, () => {
    activeIndex.value = 0;
});

function selectItem(item: CommandPaletteItem): void {
    emit("update:open", false);
    if (item.external) {
        if (import.meta.client) {
            window.open(item.to, "_blank", "noopener,noreferrer");
        }
        return;
    }
    void router.push(item.to);
}

function handleKeyDown(event: KeyboardEvent): void {
    const list = filteredItems.value;
    if (list.length === 0) {
        return;
    }
    if (event.key === "ArrowDown") {
        event.preventDefault();
        activeIndex.value = (activeIndex.value + 1) % list.length;
    } else if (event.key === "ArrowUp") {
        event.preventDefault();
        activeIndex.value = (activeIndex.value - 1 + list.length) % list.length;
    } else if (event.key === "Enter") {
        event.preventDefault();
        const selected = list[activeIndex.value];
        if (selected) {
            selectItem(selected);
        }
    }
}
</script>

<template>
    <UModal
        :open="props.open"
        title="Jump to page"
        description="Navigate to an admin console section or public page."
        :ui="{
            content: 'max-w-md divide-y divide-neutral-200 dark:divide-neutral-800',
            header: 'sr-only',
            body: 'p-0 sm:p-0',
        }"
        @update:open="emit('update:open', $event)"
    >
        <template #body>
            <div ref="inputElRef" class="border-b border-neutral-200 p-3 dark:border-neutral-800">
                <UInput
                    v-model="query"
                    icon="i-ph-magnifying-glass"
                    placeholder="Jump to page..."
                    size="sm"
                    variant="none"
                    aria-label="Jump to page"
                    class="w-full"
                    @keydown="handleKeyDown"
                />
            </div>

            <div class="max-h-96 overflow-y-auto p-2">
                <p
                    v-if="filteredItems.length === 0"
                    class="py-8 text-center text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    No matching pages.
                </p>
                <ul v-else role="listbox" aria-label="Console pages" class="space-y-0.5">
                    <li v-for="(item, idx) in filteredItems" :key="item.id">
                        <button
                            type="button"
                            role="option"
                            :aria-selected="idx === activeIndex"
                            class="flex w-full cursor-pointer items-center justify-between gap-3 rounded-lg px-2.5 py-2 text-left text-[13px]/5 transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                            :class="
                                idx === activeIndex
                                    ? 'bg-neutral-100 text-neutral-950 dark:bg-neutral-900 dark:text-white'
                                    : 'text-neutral-700 hover:bg-neutral-100/70 dark:text-neutral-300 dark:hover:bg-neutral-900/70'
                            "
                            @mouseenter="activeIndex = idx"
                            @click="selectItem(item)"
                        >
                            <span class="flex min-w-0 items-center gap-2.5">
                                <UIcon
                                    :name="item.icon"
                                    class="size-4 shrink-0 text-neutral-500 dark:text-neutral-400"
                                    aria-hidden="true"
                                />
                                <span class="truncate font-medium">{{ item.label }}</span>
                            </span>
                            <span class="flex shrink-0 items-center gap-1.5">
                                <span class="text-micro text-neutral-500 dark:text-neutral-400">
                                    {{ item.group }}
                                </span>
                                <UIcon
                                    v-if="item.external"
                                    name="i-ph-arrow-up-right"
                                    class="size-3.5 text-neutral-400 dark:text-neutral-500"
                                    aria-hidden="true"
                                />
                            </span>
                        </button>
                    </li>
                </ul>
            </div>
        </template>
    </UModal>
</template>
