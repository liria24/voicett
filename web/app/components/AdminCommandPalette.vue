<script setup lang="ts">
import {
    Command,
    CommandEmpty,
    CommandGroup,
    CommandGroupLabel,
    CommandInput,
    CommandItem,
    CommandList,
} from "@ui-sdk/vue/command";

export interface CommandPaletteItem {
    id: string;
    label: string;
    group: string;
    icon: string;
    to: string;
    keywords?: string;
    external?: boolean;
}

interface CommandPaletteGroup {
    name: string;
    items: CommandPaletteItem[];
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
const inputWrapRef = ref<HTMLElement | null>(null);

const itemById = computed(() => {
    const map = new Map<string, CommandPaletteItem>();
    for (const item of props.items) {
        map.set(item.id, item);
    }
    return map;
});

const groupedItems = computed<readonly CommandPaletteGroup[]>(() => {
    const groups: CommandPaletteGroup[] = [];
    const byName = new Map<string, CommandPaletteGroup>();
    for (const item of props.items) {
        let group = byName.get(item.group);
        if (!group) {
            group = { name: item.group, items: [] };
            byName.set(item.group, group);
            groups.push(group);
        }
        group.items.push(item);
    }
    return groups;
});

function itemKeywords(item: CommandPaletteItem): string[] {
    const parts = [item.group, ...(item.keywords?.split(/\s+/) ?? [])].filter(Boolean);
    return parts;
}

watch(
    () => props.open,
    (isOpen) => {
        if (isOpen) {
            query.value = "";
            void nextTick(() => {
                const input = inputWrapRef.value?.querySelector("input");
                input?.focus();
            });
        }
    },
);

function handleAction(value: string): void {
    const item = itemById.value.get(value);
    if (!item) {
        return;
    }
    emit("update:open", false);
    if (item.external) {
        if (import.meta.client) {
            window.open(item.to, "_blank", "noopener,noreferrer");
        }
        return;
    }
    void router.push(item.to);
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
            <Command
                v-model:query="query"
                :auto-highlight="true"
                :loop="true"
                @action="handleAction"
            >
                <div
                    ref="inputWrapRef"
                    class="flex items-center gap-2 border-b border-neutral-200 px-3.5 py-2.5 dark:border-neutral-800"
                >
                    <UIcon
                        name="i-ph-magnifying-glass"
                        class="size-4 shrink-0 text-neutral-400 dark:text-neutral-500"
                        aria-hidden="true"
                    />
                    <CommandInput
                        aria-label="Jump to page"
                        placeholder="Jump to page..."
                        class="h-7 w-full bg-transparent text-[13px]/5 text-neutral-950 placeholder:text-neutral-500 focus:outline-none dark:text-white dark:placeholder:text-neutral-400"
                    />
                </div>

                <div class="max-h-96 overflow-y-auto p-2">
                    <CommandList aria-label="Console pages" class="space-y-2">
                        <CommandGroup
                            v-for="group in groupedItems"
                            :key="group.name"
                            class="space-y-0.5"
                        >
                            <CommandGroupLabel
                                class="text-micro px-2.5 pt-1 pb-1 text-neutral-500 dark:text-neutral-400"
                            >
                                {{ group.name }}
                            </CommandGroupLabel>
                            <CommandItem
                                v-for="item in group.items"
                                :key="item.id"
                                :value="item.id"
                                :label="item.label"
                                :keywords="itemKeywords(item)"
                                class="flex w-full cursor-pointer items-center justify-between gap-3 rounded-lg px-2.5 py-2 text-left text-[13px]/5 text-neutral-700 transition-colors data-highlighted:bg-neutral-100 data-highlighted:text-neutral-950 dark:text-neutral-300 dark:data-highlighted:bg-neutral-900 dark:data-highlighted:text-white"
                            >
                                <span class="flex min-w-0 items-center gap-2.5">
                                    <UIcon
                                        :name="item.icon"
                                        class="size-4 shrink-0 text-neutral-500 dark:text-neutral-400"
                                        aria-hidden="true"
                                    />
                                    <span class="truncate font-medium">{{ item.label }}</span>
                                </span>
                                <UIcon
                                    v-if="item.external"
                                    name="i-ph-arrow-up-right"
                                    class="size-3.5 shrink-0 text-neutral-400 dark:text-neutral-500"
                                    aria-hidden="true"
                                />
                            </CommandItem>
                        </CommandGroup>
                    </CommandList>

                    <CommandEmpty
                        class="py-8 text-center text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                    >
                        No matching pages.
                    </CommandEmpty>
                </div>
            </Command>
        </template>
    </UModal>
</template>
