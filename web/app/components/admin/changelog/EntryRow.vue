<script setup lang="ts">
import type {
    AdminChangelogItem,
    ChangelogCategory,
    ChangelogStatus,
} from "~~/shared/types/voicett";
import { extractChangelogLeadParagraph } from "~~/shared/utils/changelog-text";
import { formatDateTime } from "~~/shared/utils/format";

interface RowActionMenuItem {
    label: string;
    icon: string;
    disabled?: boolean;
    to?: string;
    target?: string;
    onSelect?: () => void;
}

const props = defineProps<{
    item: AdminChangelogItem;
    timeZone: string;
    updating: boolean;
    resyncing: boolean;
    confirmingDelete: boolean;
}>();

const emit = defineEmits<{
    setStatus: [item: AdminChangelogItem, status: ChangelogStatus];
    resync: [item: AdminChangelogItem];
    requestDelete: [id: number];
    cancelDelete: [];
    confirmDelete: [item: AdminChangelogItem];
}>();

function formatCategory(category: ChangelogCategory): string {
    switch (category) {
        case "feature":
            return "Feature";
        case "improvement":
            return "Improvement";
        case "fix":
            return "Fix";
        case "announcement":
            return "Announcement";
    }
}

const categoriesLabel = computed(() => {
    const categories = props.item.categories;
    if (!categories || categories.length === 0) {
        return "Feature";
    }
    return categories.map(formatCategory).join(" / ");
});

const statusDotClass = computed(() => {
    switch (props.item.status) {
        case "published":
            return "bg-emerald-500";
        case "draft":
            return "bg-amber-500";
        case "archived":
            return "bg-neutral-400 dark:bg-neutral-600";
    }
});

const hasEnglishTranslation = computed(
    () => props.item.title_en.trim().length > 0 || props.item.body_en.trim().length > 0,
);

const leadPreview = computed(
    () => extractChangelogLeadParagraph(props.item.body_ja) || props.item.body_ja,
);

const menuItems = computed<RowActionMenuItem[][]>(() => {
    const item = props.item;
    const primaryGroup: RowActionMenuItem[] = [
        {
            label: "Edit",
            icon: "i-ph-pencil-simple",
            to: `/admin/changelog/${item.id}`,
        },
    ];
    const dangerGroup: RowActionMenuItem[] = [];

    if (item.status === "published") {
        primaryGroup.push(
            {
                label: "Open /changelog",
                icon: "i-ph-arrow-up-right",
                to: `/changelog#${item.version}`,
                target: "_blank",
            },
            {
                label: "Resync external",
                icon: "i-ph-arrows-clockwise",
                disabled: props.updating || props.resyncing,
                onSelect: () => emit("resync", item),
            },
        );
        dangerGroup.push({
            label: "Archive",
            icon: "i-ph-archive",
            disabled: props.updating || props.resyncing,
            onSelect: () => emit("setStatus", item, "archived"),
        });
    } else if (item.status === "draft") {
        primaryGroup.push({
            label: "Archive",
            icon: "i-ph-archive",
            disabled: props.updating,
            onSelect: () => emit("setStatus", item, "archived"),
        });
        dangerGroup.push({
            label: "Delete",
            icon: "i-ph-trash",
            disabled: props.updating,
            onSelect: () => emit("requestDelete", item.id),
        });
    } else {
        primaryGroup.push(
            {
                label: "Republish",
                icon: "i-ph-paper-plane-tilt",
                disabled: props.updating,
                onSelect: () => emit("setStatus", item, "published"),
            },
            {
                label: "Restore to draft",
                icon: "i-ph-arrow-counter-clockwise",
                disabled: props.updating,
                onSelect: () => emit("setStatus", item, "draft"),
            },
        );
        dangerGroup.push({
            label: "Delete",
            icon: "i-ph-trash",
            disabled: props.updating,
            onSelect: () => emit("requestDelete", item.id),
        });
    }

    return dangerGroup.length > 0 ? [primaryGroup, dangerGroup] : [primaryGroup];
});
</script>

<template>
    <li
        class="grid grid-cols-1 gap-4 px-5 py-4 transition-colors hover:bg-neutral-50/60 sm:px-6 md:grid-cols-[10.5rem_minmax(0,1fr)_auto] md:items-start md:gap-6 dark:hover:bg-neutral-900/30"
    >
        <!-- Left: Version & Status Spine -->
        <div class="flex flex-wrap items-baseline gap-x-2.5 gap-y-1 md:flex-col">
            <div class="flex items-center gap-2">
                <span
                    class="size-2 shrink-0 rounded-full"
                    :class="statusDotClass"
                    aria-hidden="true"
                />
                <code
                    class="font-id text-[15px]/6 font-semibold tracking-tight text-neutral-950 dark:text-white"
                >
                    {{ item.version }}
                </code>
            </div>
            <div
                class="flex items-center gap-1.5 text-[12px]/4 capitalize text-neutral-600 dark:text-neutral-400"
            >
                <span>{{ item.status }}</span>
                <template v-if="item.publish_seq > 0">
                    <span aria-hidden="true">·</span>
                    <span class="font-id normal-case">seq #{{ item.publish_seq }}</span>
                </template>
            </div>
            <p
                class="font-mono text-[11.5px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
            >
                {{
                    item.published_at
                        ? formatDateTime(item.published_at, timeZone)
                        : formatDateTime(item.updated_at, timeZone)
                }}
            </p>
        </div>

        <!-- Center: Bilingual Editorial Body & Delivery Meta -->
        <div class="min-w-0">
            <div
                class="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
            >
                <span class="font-medium text-neutral-700 dark:text-neutral-300">
                    {{ categoriesLabel }}
                </span>
                <span aria-hidden="true">·</span>
                <span class="font-mono text-[11.5px]/4">
                    {{ item.notify_on_join ? "/join notice" : "Web & menu only" }}
                </span>
                <span aria-hidden="true">·</span>
                <span class="font-mono text-[11.5px]/4">
                    {{ hasEnglishTranslation ? "JA + EN" : "JA only" }}
                </span>
            </div>

            <h3
                class="mt-1 text-[15px]/6 font-semibold tracking-tight text-neutral-950 dark:text-white"
            >
                <NuxtLink
                    :to="`/admin/changelog/${item.id}`"
                    class="hover:underline underline-offset-3 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                >
                    {{ item.title_ja }}
                </NuxtLink>
            </h3>
            <p
                v-if="item.title_en"
                class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
            >
                {{ item.title_en }}
            </p>

            <p
                class="mt-1.5 line-clamp-2 max-w-[65ch] text-[13px]/5 text-neutral-600 dark:text-neutral-400"
            >
                {{ leadPreview }}
            </p>

            <div
                v-if="
                    item.announce_message_id || item.github_release_url || item.external_synced_at
                "
                class="mt-2 flex flex-wrap items-center gap-x-2.5 gap-y-1 font-mono text-[11.5px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
            >
                <span v-if="item.announce_message_id">Discord posted</span>
                <a
                    v-if="item.github_release_url"
                    :href="item.github_release_url"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                >
                    GitHub Release ↗
                </a>
                <span v-if="item.external_synced_at">
                    Synced {{ formatDateTime(item.external_synced_at, timeZone) }}
                </span>
            </div>
        </div>

        <!-- Right: Publish button (drafts only) + Overflow Dropdown Menu -->
        <div class="flex shrink-0 flex-wrap items-center gap-1.5">
            <template v-if="confirmingDelete">
                <UButton
                    color="error"
                    variant="solid"
                    size="xs"
                    label="Confirm delete"
                    :loading="updating"
                    @click="emit('confirmDelete', item)"
                />
                <UButton
                    color="neutral"
                    variant="ghost"
                    size="xs"
                    label="Keep"
                    :disabled="updating"
                    @click="emit('cancelDelete')"
                />
            </template>
            <template v-else>
                <UButton
                    v-if="item.status === 'draft'"
                    color="primary"
                    variant="solid"
                    size="xs"
                    icon="i-ph-paper-plane-tilt"
                    label="Publish"
                    :loading="updating"
                    @click="emit('setStatus', item, 'published')"
                />

                <UDropdownMenu :items="menuItems" :content="{ align: 'end' }">
                    <UButton
                        color="neutral"
                        variant="outline"
                        size="xs"
                        square
                        icon="i-ph-dots-three"
                        :loading="resyncing"
                        :disabled="updating"
                        aria-label="More entry actions"
                        class="touch-target"
                    />
                </UDropdownMenu>
            </template>
        </div>
    </li>
</template>
