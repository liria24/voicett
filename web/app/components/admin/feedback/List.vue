<script setup lang="ts">
import type { DropdownMenuItem } from "@nuxt/ui";
import type { AdminFeedbackItem, FeedbackCategory } from "~~/shared/types/voicett";
import { formatDateTime, formatFeedbackCategory, formatRelativeTime } from "~~/shared/utils/format";

type ViewMode = "rendered" | "raw";

const props = defineProps<{
    items: AdminFeedbackItem[];
    selectedId?: number | null;
    pending: boolean;
    emptyMessage: string;
    issueCreationEnabled: boolean;
    updatingIds: ReadonlySet<number>;
    timeZone: string;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    select: [id: number];
    createIssue: [item: AdminFeedbackItem];
    toggleStatus: [item: AdminFeedbackItem];
    banUser: [item: AdminFeedbackItem];
    banGuild: [item: AdminFeedbackItem];
    deleteItem: [item: AdminFeedbackItem];
}>();

const activeId = ref<number | null>(props.selectedId ?? null);
const mobileDetailOpen = ref(false);
const lastAutoOpenedSelectedId = ref<number | null>(null);
const viewModeOverrides = ref<Record<number, ViewMode>>({});
const { copiedKey, copy: copyToClipboard } = useTimedClipboard(1_600);

function syncDeepLinkedSelection(
    targetId: number | null | undefined,
    list: readonly AdminFeedbackItem[],
): boolean {
    if (typeof targetId !== "number") {
        lastAutoOpenedSelectedId.value = null;
        return false;
    }
    if (!list.some((item) => item.id === targetId)) {
        return false;
    }
    activeId.value = targetId;
    if (lastAutoOpenedSelectedId.value !== targetId) {
        lastAutoOpenedSelectedId.value = targetId;
        mobileDetailOpen.value = true;
    }
    return true;
}

watch(
    () => props.selectedId,
    (next) => {
        syncDeepLinkedSelection(next, props.items);
    },
);

watch(
    () => props.items,
    (list) => {
        if (list.length === 0) {
            activeId.value = null;
            mobileDetailOpen.value = false;
            return;
        }
        if (syncDeepLinkedSelection(props.selectedId, list)) {
            return;
        }
        if (!list.some((item) => item.id === activeId.value)) {
            activeId.value = list[0]!.id;
        }
    },
    { immediate: true },
);

const selectedItem = computed<AdminFeedbackItem | null>(
    () => props.items.find((item) => item.id === activeId.value) ?? props.items[0] ?? null,
);

function hasPromptInjectionWarning(item: AdminFeedbackItem): boolean {
    return item.security_risk?.risk_level === "medium" || item.security_risk?.risk_level === "high";
}

function getViewMode(item: AdminFeedbackItem): ViewMode {
    const override = viewModeOverrides.value[item.id];
    if (override) {
        return override;
    }
    return item.security_risk?.risk_level === "high" ? "raw" : "rendered";
}

const activeViewMode = computed<ViewMode>(() =>
    selectedItem.value ? getViewMode(selectedItem.value) : "rendered",
);

function toggleRawText(): void {
    const cur = selectedItem.value;
    if (!cur) {
        return;
    }
    const next: ViewMode = activeViewMode.value === "raw" ? "rendered" : "raw";
    viewModeOverrides.value = {
        ...viewModeOverrides.value,
        [cur.id]: next,
    };
}

function categoryBadgeClass(category: FeedbackCategory): string {
    switch (category) {
        case "bug":
            return "border-rose-400/30 bg-rose-500/8 text-rose-700 dark:border-rose-400/30 dark:bg-rose-500/12 dark:text-rose-300";
        case "feature":
            return "border-blue-400/30 bg-blue-500/8 text-blue-700 dark:border-blue-400/30 dark:bg-blue-500/12 dark:text-blue-300";
        default:
            return "border-neutral-200 bg-neutral-100 text-neutral-700 dark:border-neutral-700 dark:bg-neutral-800/80 dark:text-neutral-300";
    }
}

const overflowMenuItems = computed<DropdownMenuItem[][]>(() => {
    const item = selectedItem.value;
    if (!item) {
        return [];
    }
    const modItems: DropdownMenuItem[] = [];
    if (item.user_key) {
        modItems.push({
            label: item.user_banned ? "User banned (manage)" : "Ban user",
            icon: "i-ph-prohibit",
            onSelect: () => emit("banUser", item),
        });
    }
    if (item.guild_key) {
        modItems.push({
            label: item.guild_banned ? "Guild banned (manage)" : "Ban guild",
            icon: "i-ph-shield-slash",
            onSelect: () => emit("banGuild", item),
        });
    }
    const deleteGroup: DropdownMenuItem[] = [
        {
            label: "Delete feedback",
            icon: "i-ph-trash",
            color: "error",
            disabled: props.updatingIds.has(item.id),
            onSelect: () => emit("deleteItem", item),
        },
    ];
    return modItems.length > 0 ? [modItems, deleteGroup] : [deleteGroup];
});

function selectItem(item: AdminFeedbackItem): void {
    activeId.value = item.id;
    lastAutoOpenedSelectedId.value = item.id;
    mobileDetailOpen.value = true;
    emit("select", item.id);
}
</script>

<template>
    <div v-if="pending" class="space-y-3 p-5 sm:p-6" aria-hidden="true">
        <USkeleton class="h-16 w-full rounded-lg" />
        <USkeleton class="h-16 w-full rounded-lg" />
        <USkeleton class="h-16 w-full rounded-lg" />
    </div>

    <AdminEmptyState
        v-else-if="items.length === 0"
        figure="drawer"
        figure-label="No feedback submissions"
        :description="emptyMessage"
        padding-class="py-12 px-5"
    />

    <div
        v-else
        class="grid flex-1 grid-cols-1 lg:grid-cols-[minmax(19rem,23rem)_minmax(0,1fr)] lg:divide-x lg:divide-neutral-200 dark:lg:divide-neutral-800"
    >
        <!-- Compact Privacy-First Left Queue (no guild/author names, no top-left status dot) -->
        <div
            class="min-w-0 divide-y divide-neutral-200/80 dark:divide-neutral-800/80"
            :class="mobileDetailOpen ? 'hidden lg:block' : 'block'"
            role="list"
            aria-label="Feedback queue"
        >
            <button
                v-for="item in items"
                :key="item.id"
                type="button"
                role="listitem"
                class="flex w-full cursor-pointer flex-col gap-2 border-s-2 px-5 py-3.5 text-left transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                :class="
                    selectedItem?.id === item.id
                        ? 'border-s-neutral-950 bg-neutral-100/80 dark:border-s-white dark:bg-neutral-900'
                        : 'border-s-transparent hover:bg-neutral-50 dark:hover:bg-neutral-900/50'
                "
                @click="selectItem(item)"
            >
                <p
                    class="line-clamp-2 text-[13.5px]/5"
                    :class="
                        item.status === 'resolved'
                            ? 'text-neutral-500 dark:text-neutral-400'
                            : 'font-medium text-neutral-900 dark:text-neutral-100'
                    "
                >
                    {{ item.message }}
                </p>

                <div class="flex items-center justify-between gap-2">
                    <div class="flex min-w-0 items-center gap-1.5">
                        <span
                            class="inline-flex shrink-0 items-center rounded-md border px-1.5 py-px text-[11px]/4 font-medium"
                            :class="categoryBadgeClass(item.category)"
                        >
                            {{ formatFeedbackCategory(item.category) }}
                        </span>

                        <span
                            v-if="item.status === 'resolved'"
                            class="inline-flex shrink-0 items-center gap-1 text-[11.5px]/4 font-medium text-emerald-700 dark:text-emerald-400"
                        >
                            <UIcon
                                name="i-ph-check-circle-fill"
                                class="size-3.5"
                                aria-hidden="true"
                            />
                            <span>Resolved</span>
                        </span>

                        <UTooltip
                            v-if="hasPromptInjectionWarning(item)"
                            text="Prompt injection warning"
                        >
                            <UIcon
                                name="i-ph-shield-warning"
                                class="size-3.5 shrink-0 text-amber-600 dark:text-amber-400"
                                aria-label="Prompt injection warning"
                            />
                        </UTooltip>
                    </div>

                    <div
                        class="flex shrink-0 items-center gap-2 font-mono text-[11.5px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        <span
                            v-if="item.linked_issue"
                            class="text-neutral-700 dark:text-neutral-300"
                        >
                            #{{ item.linked_issue.issue_number }}
                        </span>
                        <span>{{ formatRelativeTime(item.created_at, snapshotNowMs) }}</span>
                    </div>
                </div>
            </button>
        </div>

        <!-- Spacious Right Triage Inspector -->
        <div
            v-if="selectedItem"
            class="flex min-w-0 flex-col p-6 sm:p-8"
            :class="mobileDetailOpen ? 'flex' : 'hidden lg:flex'"
        >
            <div class="mb-4 lg:hidden">
                <UButton
                    type="button"
                    color="neutral"
                    variant="ghost"
                    size="sm"
                    icon="i-ph-arrow-left"
                    label="Back to queue"
                    class="-ms-2"
                    @click="mobileDetailOpen = false"
                />
            </div>

            <!-- Strict Single-Row Inspector Header with Icon Actions + Overflow Menu -->
            <div
                class="flex flex-nowrap items-center justify-between gap-3 border-b border-neutral-200 pb-4 dark:border-neutral-800"
            >
                <div class="flex min-w-0 items-center gap-2 overflow-hidden">
                    <span
                        class="font-id shrink-0 text-[13px]/5 font-semibold text-neutral-950 dark:text-white"
                    >
                        #{{ selectedItem.id }}
                    </span>
                    <span
                        class="inline-flex shrink-0 items-center rounded-md border px-2 py-0.5 text-[11.5px]/4 font-medium"
                        :class="categoryBadgeClass(selectedItem.category)"
                    >
                        {{ formatFeedbackCategory(selectedItem.category) }}
                    </span>
                    <span
                        v-if="selectedItem.status === 'resolved'"
                        class="inline-flex shrink-0 items-center gap-1 rounded-full bg-emerald-500/10 px-2 py-0.5 text-[11.5px]/4 font-medium text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-400"
                    >
                        <UIcon name="i-ph-check-circle-fill" class="size-3.5" aria-hidden="true" />
                        <span>Resolved</span>
                    </span>
                    <span
                        class="hidden truncate font-mono text-[12px]/4 text-neutral-500 sm:inline dark:text-neutral-400"
                    >
                        {{ formatRelativeTime(selectedItem.created_at, snapshotNowMs) }}
                    </span>
                </div>

                <div class="flex shrink-0 items-center gap-1.5">
                    <UTooltip
                        v-if="selectedItem.linked_issue"
                        :text="`Open GitHub issue #${selectedItem.linked_issue.issue_number}`"
                    >
                        <UButton
                            :to="selectedItem.linked_issue.issue_url"
                            target="_blank"
                            external
                            color="neutral"
                            variant="outline"
                            size="xs"
                            icon="i-ph-github-logo"
                            trailing-icon="i-ph-arrow-up-right"
                            :label="`#${selectedItem.linked_issue.issue_number}`"
                            class="font-mono"
                        />
                    </UTooltip>
                    <UTooltip
                        v-else
                        :text="
                            issueCreationEnabled
                                ? 'Create GitHub issue'
                                : 'Configure GitHub App credentials (non read-only) to create issues'
                        "
                    >
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="xs"
                            square
                            icon="i-ph-git-branch"
                            aria-label="Create GitHub issue"
                            :disabled="!issueCreationEnabled"
                            class="touch-target"
                            @click="emit('createIssue', selectedItem)"
                        />
                    </UTooltip>

                    <UTooltip
                        :text="
                            selectedItem.status === 'open' ? 'Mark as resolved' : 'Reopen feedback'
                        "
                    >
                        <UButton
                            :color="selectedItem.status === 'open' ? 'primary' : 'neutral'"
                            :variant="selectedItem.status === 'open' ? 'solid' : 'outline'"
                            size="xs"
                            square
                            :icon="
                                selectedItem.status === 'open'
                                    ? 'i-ph-check'
                                    : 'i-ph-arrow-counter-clockwise'
                            "
                            :aria-label="
                                selectedItem.status === 'open'
                                    ? 'Resolve feedback'
                                    : 'Reopen feedback'
                            "
                            :loading="updatingIds.has(selectedItem.id)"
                            class="touch-target"
                            @click="emit('toggleStatus', selectedItem)"
                        />
                    </UTooltip>

                    <UDropdownMenu :items="overflowMenuItems" :content="{ align: 'end' }">
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="xs"
                            square
                            icon="i-ph-dots-three"
                            aria-label="More feedback actions"
                            class="touch-target"
                        />
                    </UDropdownMenu>
                </div>
            </div>

            <!-- Main Reading Column (max-w-64ch) -->
            <div class="mt-6 max-w-[64ch] space-y-5">
                <!-- Prompt Injection Warning Banner -->
                <div
                    v-if="hasPromptInjectionWarning(selectedItem) && selectedItem.security_risk"
                    role="alert"
                    class="flex items-start gap-3 rounded-lg border border-amber-500/30 bg-amber-500/6 px-4 py-3 text-[13px]/5 text-neutral-900 dark:border-amber-400/25 dark:bg-amber-500/10 dark:text-neutral-100"
                >
                    <UIcon
                        name="i-ph-shield-warning"
                        class="mt-0.5 size-4 shrink-0 text-amber-600 dark:text-amber-400"
                    />
                    <div class="min-w-0 space-y-1">
                        <p class="font-medium">
                            Prompt injection risk ({{ selectedItem.security_risk.risk_level }})
                        </p>
                        <p class="text-[12px]/4 text-neutral-600 dark:text-neutral-400">
                            Signals: {{ selectedItem.security_risk.signals.join(", ") }}. Inspect
                            manually in raw text view and avoid forwarding to automated AI
                            workflows.
                        </p>
                    </div>
                </div>

                <!-- Message Body -->
                <div>
                    <pre
                        v-if="activeViewMode === 'raw'"
                        tabindex="0"
                        class="overflow-x-auto whitespace-pre-wrap wrap-break-word rounded-lg border border-neutral-200 bg-neutral-50 px-4 py-3.5 font-mono text-[13px] leading-relaxed text-neutral-800 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:border-neutral-800 dark:bg-neutral-900/70 dark:text-neutral-200 dark:focus-visible:outline-white"
                        >{{ selectedItem.message }}</pre>

                    <div v-else class="py-0.5">
                        <ClientOnly>
                            <AdminFeedbackMarkdown :content="selectedItem.message" />
                            <template #fallback>
                                <p
                                    class="whitespace-pre-wrap wrap-break-word text-[14px] leading-relaxed text-neutral-900 dark:text-neutral-100"
                                >
                                    {{ selectedItem.message }}
                                </p>
                            </template>
                        </ClientOnly>
                    </div>

                    <!-- Nuxt UI link-style View raw text toggle directly below body -->
                    <div class="mt-3">
                        <UButton
                            type="button"
                            color="neutral"
                            variant="link"
                            size="xs"
                            :icon="activeViewMode === 'raw' ? 'i-ph-article' : 'i-ph-code'"
                            :label="
                                activeViewMode === 'raw' ? 'View formatted text' : 'View raw text'
                            "
                            class="px-0 text-[12px]/4 text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white"
                            @click="toggleRawText"
                        />
                    </div>
                </div>

                <!-- Pseudonymized Metadata Grid -->
                <dl
                    class="grid grid-cols-1 gap-x-8 gap-y-4 border-t border-neutral-200 pt-5 text-[13px]/5 sm:grid-cols-2 dark:border-neutral-800"
                >
                    <div>
                        <dt class="text-micro text-neutral-500 dark:text-neutral-400">User key</dt>
                        <dd class="mt-1 flex items-center gap-2">
                            <button
                                v-if="selectedItem.user_key"
                                type="button"
                                class="font-id group/id inline-flex cursor-pointer items-center gap-1 rounded text-[12.5px]/5 font-medium text-neutral-950 transition-colors hover:text-neutral-700 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:hover:text-neutral-300 dark:focus-visible:outline-white"
                                :aria-label="
                                    copiedKey === selectedItem.user_key
                                        ? `Copied user key ${selectedItem.user_key}`
                                        : `Copy user key ${selectedItem.user_key}`
                                "
                                @click="
                                    copyToClipboard(selectedItem.user_key, selectedItem.user_key)
                                "
                            >
                                <span>
                                    {{
                                        copiedKey === selectedItem.user_key
                                            ? "Copied"
                                            : selectedItem.user_key
                                    }}
                                </span>
                                <UIcon
                                    :name="
                                        copiedKey === selectedItem.user_key
                                            ? 'i-ph-check'
                                            : 'i-ph-copy'
                                    "
                                    class="size-3.5 shrink-0 opacity-0 transition-opacity group-hover/id:opacity-100 group-focus-visible/id:opacity-100"
                                    :class="
                                        copiedKey === selectedItem.user_key ? 'opacity-100' : ''
                                    "
                                />
                            </button>
                            <span v-else class="text-neutral-500 dark:text-neutral-400">-</span>
                            <span
                                v-if="selectedItem.user_banned"
                                class="rounded border border-rose-500/30 bg-rose-500/10 px-1.5 py-px font-mono text-[10.5px]/4 font-medium text-rose-700 dark:text-rose-300"
                            >
                                Banned
                            </span>
                        </dd>
                    </div>
                    <div>
                        <dt class="text-micro text-neutral-500 dark:text-neutral-400">Guild key</dt>
                        <dd class="mt-1 flex items-center gap-2">
                            <button
                                v-if="selectedItem.guild_key"
                                type="button"
                                class="font-id group/id inline-flex cursor-pointer items-center gap-1 rounded text-[12.5px]/5 font-medium text-neutral-950 transition-colors hover:text-neutral-700 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:hover:text-neutral-300 dark:focus-visible:outline-white"
                                :aria-label="
                                    copiedKey === selectedItem.guild_key
                                        ? `Copied guild key ${selectedItem.guild_key}`
                                        : `Copy guild key ${selectedItem.guild_key}`
                                "
                                @click="
                                    copyToClipboard(selectedItem.guild_key, selectedItem.guild_key)
                                "
                            >
                                <span>
                                    {{
                                        copiedKey === selectedItem.guild_key
                                            ? "Copied"
                                            : selectedItem.guild_key
                                    }}
                                </span>
                                <UIcon
                                    :name="
                                        copiedKey === selectedItem.guild_key
                                            ? 'i-ph-check'
                                            : 'i-ph-copy'
                                    "
                                    class="size-3.5 shrink-0 opacity-0 transition-opacity group-hover/id:opacity-100 group-focus-visible/id:opacity-100"
                                    :class="
                                        copiedKey === selectedItem.guild_key ? 'opacity-100' : ''
                                    "
                                />
                            </button>
                            <span v-else class="text-neutral-500 dark:text-neutral-400">-</span>
                            <span
                                v-if="selectedItem.guild_banned"
                                class="rounded border border-rose-500/30 bg-rose-500/10 px-1.5 py-px font-mono text-[10.5px]/4 font-medium text-rose-700 dark:text-rose-300"
                            >
                                Banned
                            </span>
                        </dd>
                    </div>
                    <div>
                        <dt class="text-micro text-neutral-500 dark:text-neutral-400">Submitted</dt>
                        <dd
                            class="mt-1 font-mono text-[12.5px]/5 tabular-nums text-neutral-800 dark:text-neutral-200"
                        >
                            {{ formatDateTime(selectedItem.created_at, timeZone) }}
                        </dd>
                    </div>
                    <div v-if="selectedItem.resolved_at">
                        <dt class="text-micro text-neutral-500 dark:text-neutral-400">Resolved</dt>
                        <dd
                            class="mt-1 font-mono text-[12.5px]/5 tabular-nums text-neutral-800 dark:text-neutral-200"
                        >
                            {{ formatDateTime(selectedItem.resolved_at, timeZone) }}
                        </dd>
                    </div>
                </dl>
            </div>

            <span class="sr-only" aria-live="polite">
                {{ copiedKey ? `Copied key ${copiedKey}` : "" }}
            </span>
        </div>
    </div>
</template>
