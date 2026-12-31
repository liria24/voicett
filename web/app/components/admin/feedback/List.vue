<script setup lang="ts">
import type { SegmentedOption } from "~~/shared/types/dashboard";
import type { AdminFeedbackItem } from "~~/shared/types/voicett";
import { formatDateTime, formatFeedbackCategory, formatRelativeTime } from "~~/shared/utils/format";

type ViewMode = "rendered" | "raw";

const VIEW_MODE_OPTIONS: readonly SegmentedOption<ViewMode>[] = [
    { value: "rendered", label: "Rendered" },
    { value: "raw", label: "Raw" },
];

const props = defineProps<{
    items: AdminFeedbackItem[];
    pending: boolean;
    emptyMessage: string;
    issueCreationEnabled: boolean;
    updatingIds: ReadonlySet<number>;
    timeZone: string;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    createIssue: [item: AdminFeedbackItem];
    toggleStatus: [item: AdminFeedbackItem];
    banUser: [item: AdminFeedbackItem];
    banGuild: [item: AdminFeedbackItem];
    deleteItem: [item: AdminFeedbackItem];
}>();

const selectedId = ref<number | null>(null);
const mobileDetailOpen = ref(false);
const viewModeOverrides = ref<Record<number, ViewMode>>({});
const { copiedKey, copy: copyToClipboard } = useTimedClipboard(1_600);

watch(
    () => props.items,
    (list) => {
        if (list.length === 0) {
            selectedId.value = null;
            mobileDetailOpen.value = false;
            return;
        }
        if (!list.some((item) => item.id === selectedId.value)) {
            selectedId.value = list[0]!.id;
        }
    },
    { immediate: true },
);

const selectedItem = computed<AdminFeedbackItem | null>(
    () => props.items.find((item) => item.id === selectedId.value) ?? props.items[0] ?? null,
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

const activeViewMode = computed<ViewMode>({
    get: () => (selectedItem.value ? getViewMode(selectedItem.value) : "rendered"),
    set: (next: ViewMode) => {
        if (!selectedItem.value) {
            return;
        }
        viewModeOverrides.value = {
            ...viewModeOverrides.value,
            [selectedItem.value.id]: next,
        };
    },
});

function selectItem(item: AdminFeedbackItem): void {
    selectedId.value = item.id;
    mobileDetailOpen.value = true;
}
</script>

<template>
    <div v-if="pending" class="space-y-3 p-4 sm:p-6" aria-hidden="true">
        <USkeleton class="h-16 w-full rounded-lg" />
        <USkeleton class="h-16 w-full rounded-lg" />
        <USkeleton class="h-16 w-full rounded-lg" />
    </div>

    <AdminEmptyState
        v-else-if="items.length === 0"
        figure="drawer"
        figure-label="No feedback submissions"
        :description="emptyMessage"
        padding-class="py-12 px-4"
    />

    <div
        v-else
        class="grid flex-1 grid-cols-1 lg:grid-cols-[minmax(19rem,24rem)_minmax(0,1fr)] lg:divide-x lg:divide-neutral-200 dark:lg:divide-neutral-800"
    >
        <!-- Left Master Triage Queue -->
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
                class="flex w-full cursor-pointer flex-col gap-1.5 border-s-2 px-4 py-3.5 text-left transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                :class="
                    selectedItem?.id === item.id
                        ? 'border-s-neutral-950 bg-neutral-100/80 dark:border-s-white dark:bg-neutral-900'
                        : 'border-s-transparent hover:bg-neutral-50 dark:hover:bg-neutral-900/50'
                "
                @click="selectItem(item)"
            >
                <div class="flex items-center justify-between gap-2">
                    <div class="flex min-w-0 items-center gap-1.5">
                        <span
                            class="size-1.5 shrink-0 rounded-full"
                            :class="
                                item.status === 'open'
                                    ? 'bg-emerald-500'
                                    : 'bg-neutral-400 dark:bg-neutral-600'
                            "
                            aria-hidden="true"
                        />
                        <span
                            class="truncate text-[13px]/5 font-medium text-neutral-950 dark:text-white"
                        >
                            {{ formatFeedbackCategory(item.category) }}
                        </span>
                        <UIcon
                            v-if="hasPromptInjectionWarning(item)"
                            name="i-ph-shield-warning"
                            class="size-3.5 shrink-0 text-amber-600 dark:text-amber-400"
                            aria-label="Prompt injection warning"
                        />
                    </div>
                    <span
                        class="shrink-0 text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ formatRelativeTime(item.created_at, snapshotNowMs) }}
                    </span>
                </div>

                <p class="line-clamp-2 text-[13px]/5 text-neutral-700 dark:text-neutral-300">
                    {{ item.message }}
                </p>

                <div
                    class="flex items-center justify-between gap-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                >
                    <span class="font-id truncate">
                        {{ item.guild_key }} · {{ item.user_key }}
                    </span>
                    <span
                        v-if="item.linked_issue"
                        class="font-id shrink-0 text-neutral-700 dark:text-neutral-300"
                    >
                        #{{ item.linked_issue.issue_number }}
                    </span>
                </div>
            </button>
        </div>

        <!-- Right Triage Inspector -->
        <div
            v-if="selectedItem"
            class="flex min-w-0 flex-col justify-between p-4 sm:p-6"
            :class="mobileDetailOpen ? 'flex' : 'hidden lg:flex'"
        >
            <div class="space-y-5">
                <div class="lg:hidden">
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

                <!-- Inspector Header + Rendered/Raw Switch -->
                <div class="flex flex-wrap items-center justify-between gap-3">
                    <div class="flex flex-wrap items-center gap-2">
                        <span
                            class="inline-flex items-center gap-1.5 text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                        >
                            <span
                                class="size-2 shrink-0 rounded-full"
                                :class="
                                    selectedItem.status === 'open'
                                        ? 'bg-emerald-500'
                                        : 'bg-neutral-400 dark:bg-neutral-600'
                                "
                                aria-hidden="true"
                            />
                            <span>{{ formatFeedbackCategory(selectedItem.category) }}</span>
                        </span>
                        <span class="font-id text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                            #{{ selectedItem.id }}
                        </span>
                        <span
                            class="text-[12px]/4 capitalize text-neutral-500 dark:text-neutral-400"
                        >
                            · {{ selectedItem.status }}
                        </span>
                    </div>

                    <SegmentedControl
                        v-model="activeViewMode"
                        :options="VIEW_MODE_OPTIONS"
                        label="Feedback message format"
                        size="xs"
                    />
                </div>

                <!-- Guardrail strip BEFORE untrusted user submission -->
                <div
                    v-if="hasPromptInjectionWarning(selectedItem) && selectedItem.security_risk"
                    role="alert"
                    class="flex items-start gap-3 rounded-lg border border-neutral-200 bg-neutral-50 px-3.5 py-3 text-[13px]/5 text-neutral-900 dark:border-neutral-800 dark:bg-neutral-900/70 dark:text-neutral-100"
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
                            manually in Raw view and avoid forwarding to automated AI workflows.
                        </p>
                    </div>
                </div>

                <!-- Message Body -->
                <pre
                    v-if="activeViewMode === 'raw'"
                    tabindex="0"
                    class="max-w-[70ch] overflow-x-auto whitespace-pre-wrap wrap-break-word rounded-lg border border-neutral-200 bg-neutral-50 px-4 py-3 font-mono text-[13px] leading-relaxed text-neutral-800 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:border-neutral-800 dark:bg-neutral-900/70 dark:text-neutral-200 dark:focus-visible:outline-white"
                    >{{ selectedItem.message }}</pre>

                <div
                    v-else
                    class="max-w-[70ch] rounded-lg border border-neutral-200/80 bg-white px-4 py-3 dark:border-neutral-800 dark:bg-neutral-950"
                >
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

                <!-- Pseudonymized Metadata grid -->
                <dl
                    class="grid grid-cols-1 gap-x-6 gap-y-3 border-t border-neutral-200 pt-4 text-[13px]/5 sm:grid-cols-2 dark:border-neutral-800"
                >
                    <div>
                        <dt class="text-micro text-neutral-500 dark:text-neutral-400">Guild key</dt>
                        <dd class="mt-0.5 flex items-center gap-2">
                            <button
                                v-if="selectedItem.guild_key"
                                type="button"
                                class="font-id group/id inline-flex cursor-pointer items-center gap-1 rounded font-medium text-neutral-950 transition-colors hover:text-neutral-700 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:hover:text-neutral-300 dark:focus-visible:outline-white"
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
                                class="rounded border border-neutral-300 px-1.5 py-px text-[11px]/4 text-neutral-600 dark:border-neutral-700 dark:text-neutral-300"
                            >
                                Banned
                            </span>
                        </dd>
                    </div>
                    <div>
                        <dt class="text-micro text-neutral-500 dark:text-neutral-400">User key</dt>
                        <dd class="mt-0.5 flex items-center gap-2">
                            <button
                                v-if="selectedItem.user_key"
                                type="button"
                                class="font-id group/id inline-flex cursor-pointer items-center gap-1 rounded font-medium text-neutral-950 transition-colors hover:text-neutral-700 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:hover:text-neutral-300 dark:focus-visible:outline-white"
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
                                class="rounded border border-neutral-300 px-1.5 py-px text-[11px]/4 text-neutral-600 dark:border-neutral-700 dark:text-neutral-300"
                            >
                                Banned
                            </span>
                        </dd>
                    </div>
                    <div>
                        <dt class="text-micro text-neutral-500 dark:text-neutral-400">Submitted</dt>
                        <dd class="mt-0.5 tabular-nums text-neutral-800 dark:text-neutral-200">
                            {{ formatDateTime(selectedItem.created_at, timeZone) }}
                        </dd>
                    </div>
                    <div v-if="selectedItem.resolved_at">
                        <dt class="text-micro text-neutral-500 dark:text-neutral-400">Resolved</dt>
                        <dd class="mt-0.5 tabular-nums text-neutral-800 dark:text-neutral-200">
                            {{ formatDateTime(selectedItem.resolved_at, timeZone) }}
                        </dd>
                    </div>
                </dl>
            </div>

            <!-- Action Footer -->
            <div
                class="mt-6 flex flex-wrap items-center justify-between gap-3 border-t border-neutral-200 pt-4 dark:border-neutral-800"
            >
                <div class="flex flex-wrap items-center gap-2">
                    <UButton
                        v-if="selectedItem.linked_issue"
                        :to="selectedItem.linked_issue.issue_url"
                        target="_blank"
                        external
                        color="neutral"
                        variant="outline"
                        size="sm"
                        icon="i-ph-github-logo"
                        trailing-icon="i-ph-arrow-up-right"
                        :label="`Issue #${selectedItem.linked_issue.issue_number}`"
                    />
                    <UTooltip
                        v-else
                        :disabled="issueCreationEnabled"
                        text="Configure GitHub App credentials (non read-only) to create issues"
                    >
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-git-branch"
                            label="Create issue"
                            :disabled="!issueCreationEnabled"
                            @click="emit('createIssue', selectedItem)"
                        />
                    </UTooltip>

                    <UButton
                        v-if="selectedItem.user_key"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        icon="i-ph-prohibit"
                        label="Ban user"
                        @click="emit('banUser', selectedItem)"
                    />
                    <UButton
                        v-if="selectedItem.guild_key"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        icon="i-ph-shield-slash"
                        label="Ban guild"
                        @click="emit('banGuild', selectedItem)"
                    />
                </div>

                <div class="flex items-center gap-2">
                    <UButton
                        color="neutral"
                        variant="ghost"
                        size="sm"
                        icon="i-ph-trash"
                        label="Delete"
                        :disabled="updatingIds.has(selectedItem.id)"
                        @click="emit('deleteItem', selectedItem)"
                    />
                    <UButton
                        :color="selectedItem.status === 'open' ? 'primary' : 'neutral'"
                        :variant="selectedItem.status === 'open' ? 'solid' : 'outline'"
                        size="sm"
                        :icon="
                            selectedItem.status === 'open'
                                ? 'i-ph-check'
                                : 'i-ph-arrow-counter-clockwise'
                        "
                        :label="selectedItem.status === 'open' ? 'Resolve' : 'Reopen'"
                        :loading="updatingIds.has(selectedItem.id)"
                        @click="emit('toggleStatus', selectedItem)"
                    />
                </div>
            </div>

            <span class="sr-only" aria-live="polite">
                {{ copiedKey ? `Copied key ${copiedKey}` : "" }}
            </span>
        </div>
    </div>
</template>
