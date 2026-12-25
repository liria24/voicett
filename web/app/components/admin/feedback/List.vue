<script setup lang="ts">
import type { AdminFeedbackItem } from "~~/shared/types/voicett";
import { formatDateTime, formatFeedbackCategory } from "~~/shared/utils/format";

defineProps<{
    items: AdminFeedbackItem[];
    pending: boolean;
    emptyMessage: string;
    issueCreationEnabled: boolean;
    updatingIds: ReadonlySet<number>;
    timeZone: string;
}>();

const emit = defineEmits<{
    createIssue: [item: AdminFeedbackItem];
    toggleStatus: [item: AdminFeedbackItem];
}>();

const rawViewOverrides = ref<Record<number, boolean>>({});

function isRawView(item: AdminFeedbackItem): boolean {
    const override = rawViewOverrides.value[item.id];
    if (override !== undefined) {
        return override;
    }
    return item.security_risk?.risk_level === "high";
}

function toggleRawView(item: AdminFeedbackItem): void {
    rawViewOverrides.value = {
        ...rawViewOverrides.value,
        [item.id]: !isRawView(item),
    };
}
</script>

<template>
    <div v-if="pending" class="space-y-3" aria-hidden="true">
        <USkeleton class="h-20 w-full rounded-lg" />
        <USkeleton class="h-20 w-full rounded-lg" />
    </div>

    <AdminEmptyState
        v-else-if="items.length === 0"
        figure="drawer"
        figure-label="No feedback submissions"
        :description="emptyMessage"
        padding-class="py-12"
    />

    <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
        <li
            v-for="item in items"
            :key="item.id"
            class="flex flex-col justify-between gap-4 py-4 first:pt-0 last:pb-0 sm:flex-row sm:items-start"
        >
            <div class="min-w-0 flex-1">
                <div
                    class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    <span
                        class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white"
                    >
                        <span
                            class="size-1.5 rounded-full"
                            :class="
                                item.status === 'open'
                                    ? 'bg-emerald-500'
                                    : 'bg-neutral-400 dark:bg-neutral-600'
                            "
                        />
                        <span>{{ formatFeedbackCategory(item.category) }}</span>
                    </span>
                    <span aria-hidden="true">·</span>
                    <span
                        class="truncate text-neutral-700 dark:text-neutral-300"
                        :title="item.guild_id"
                    >
                        {{ item.guild_name }}
                    </span>
                    <span aria-hidden="true">·</span>
                    <span class="truncate" :title="item.user_id">
                        {{ item.user_name }}
                    </span>
                    <span aria-hidden="true">·</span>
                    <span class="tabular-nums">
                        {{ formatDateTime(item.created_at, timeZone) }}
                    </span>
                    <span aria-hidden="true">·</span>
                    <button
                        type="button"
                        :aria-pressed="isRawView(item)"
                        class="touch-target cursor-pointer rounded text-[13px]/5 underline underline-offset-3 transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                        :class="
                            isRawView(item)
                                ? 'font-medium text-neutral-950 decoration-neutral-950 dark:text-white dark:decoration-white'
                                : 'text-neutral-600 decoration-neutral-300 hover:text-neutral-950 hover:decoration-neutral-950 dark:text-neutral-400 dark:decoration-neutral-700 dark:hover:text-white dark:hover:decoration-white'
                        "
                        @click="toggleRawView(item)"
                    >
                        Raw
                    </button>
                </div>

                <pre
                    v-if="isRawView(item)"
                    tabindex="0"
                    class="mt-2 max-w-[65ch] overflow-x-auto whitespace-pre-wrap wrap-break-word rounded-lg border border-neutral-200 bg-neutral-50 px-3 py-2 font-mono text-[13px] leading-relaxed text-neutral-800 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:border-neutral-800 dark:bg-neutral-900/70 dark:text-neutral-200 dark:focus-visible:outline-white"
                    >{{ item.message }}</pre>

                <div v-else class="mt-2 max-w-[65ch]">
                    <ClientOnly>
                        <AdminFeedbackMarkdown :content="item.message" />
                        <template #fallback>
                            <p
                                class="whitespace-pre-wrap wrap-break-word text-[14px] leading-relaxed text-neutral-900 dark:text-neutral-100"
                            >
                                {{ item.message }}
                            </p>
                        </template>
                    </ClientOnly>
                </div>

                <div
                    v-if="
                        item.security_risk &&
                        (item.security_risk.risk_level === 'medium' ||
                            item.security_risk.risk_level === 'high')
                    "
                    class="mt-2.5 flex max-w-[65ch] flex-wrap items-center gap-2 rounded-lg border border-neutral-200 bg-neutral-50 px-3 py-2 text-[13px]/5 text-neutral-900 dark:border-neutral-800 dark:bg-neutral-900/70 dark:text-neutral-100"
                >
                    <UIcon
                        name="i-ph-shield-warning"
                        class="size-4 shrink-0 text-amber-600 dark:text-amber-400"
                    />
                    <span class="font-medium">
                        Prompt injection risk ({{ item.security_risk.risk_level }})
                    </span>
                    <span class="text-neutral-600 dark:text-neutral-400">
                        {{ item.security_risk.signals.join(", ") }}
                    </span>
                </div>

                <p
                    v-if="item.resolved_at"
                    class="mt-1.5 text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    Resolved {{ formatDateTime(item.resolved_at, timeZone) }}
                </p>
            </div>

            <div class="flex shrink-0 flex-wrap items-center gap-2">
                <UButton
                    v-if="item.linked_issue"
                    :to="item.linked_issue.issue_url"
                    target="_blank"
                    external
                    color="neutral"
                    variant="outline"
                    size="sm"
                    icon="i-ph-github-logo"
                    trailing-icon="i-ph-arrow-up-right"
                    :label="`Issue #${item.linked_issue.issue_number}`"
                    class="bg-white dark:bg-neutral-950"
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
                        class="bg-white dark:bg-neutral-950"
                        @click="emit('createIssue', item)"
                    />
                </UTooltip>

                <UButton
                    color="neutral"
                    variant="outline"
                    size="sm"
                    :icon="item.status === 'open' ? 'i-ph-check' : 'i-ph-arrow-counter-clockwise'"
                    :label="item.status === 'open' ? 'Resolve' : 'Reopen'"
                    :loading="updatingIds.has(item.id)"
                    class="bg-white dark:bg-neutral-950"
                    @click="emit('toggleStatus', item)"
                />
            </div>
        </li>
    </ul>
</template>
