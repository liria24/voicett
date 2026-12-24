<script setup lang="ts">
import type { AdminFeedbackItem } from "~~/shared/types/voicett";
import { formatDateTime, formatFeedbackCategory, formatNumber } from "~~/shared/utils/format";

defineProps<{
    items: AdminFeedbackItem[];
    pending: boolean;
    emptyMessage: string;
    issueCreationEnabled: boolean;
    updatingIds: ReadonlySet<number>;
}>();

const emit = defineEmits<{
    createIssue: [item: AdminFeedbackItem];
    toggleStatus: [item: AdminFeedbackItem];
}>();
</script>

<template>
    <section
        class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex items-baseline justify-between gap-2">
            <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">Submissions</h2>
            <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                {{ formatNumber(items.length) }}
            </span>
        </div>

        <div v-if="pending" class="space-y-3" aria-hidden="true">
            <USkeleton class="h-20 w-full rounded-lg" />
            <USkeleton class="h-20 w-full rounded-lg" />
        </div>

        <AdminEmptyState
            v-else-if="items.length === 0"
            :description="emptyMessage"
            padding-class="py-12"
        />

        <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
            <li
                v-for="item in items"
                :key="item.id"
                class="flex flex-col justify-between gap-4 py-4 first:pt-1 last:pb-1 sm:flex-row sm:items-start"
            >
                <div class="min-w-0 flex-1">
                    <div
                        class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px] text-neutral-500 dark:text-neutral-400"
                    >
                        <span
                            class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white"
                        >
                            <span
                                class="h-1.5 w-1.5 rounded-full"
                                :class="
                                    item.status === 'open'
                                        ? 'bg-emerald-500'
                                        : 'bg-neutral-300 dark:bg-neutral-700'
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
                            {{ formatDateTime(item.created_at) }}
                        </span>
                    </div>

                    <p
                        class="mt-2 max-w-[65ch] whitespace-pre-wrap break-words text-[14px] leading-relaxed text-neutral-900 dark:text-neutral-100"
                    >
                        {{ item.message }}
                    </p>

                    <div
                        v-if="
                            item.security_risk &&
                            (item.security_risk.risk_level === 'medium' ||
                                item.security_risk.risk_level === 'high')
                        "
                        class="mt-2 flex flex-wrap items-center gap-2 rounded-lg border border-amber-200 bg-amber-50 px-2.5 py-1.5 text-[12px] text-amber-900 dark:border-amber-900/60 dark:bg-amber-950/40 dark:text-amber-200"
                    >
                        <UIcon name="i-ph-shield-warning" class="size-3.5 shrink-0" />
                        <span class="font-medium">
                            Prompt injection risk ({{ item.security_risk.risk_level }})
                        </span>
                        <span class="text-amber-700 dark:text-amber-300">
                            {{ item.security_risk.signals.join(", ") }}
                        </span>
                    </div>

                    <p
                        v-if="item.resolved_at"
                        class="mt-1.5 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        Resolved {{ formatDateTime(item.resolved_at) }}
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
                        :icon="
                            item.status === 'open'
                                ? 'i-ph-check'
                                : 'i-ph-arrow-counter-clockwise'
                        "
                        :label="item.status === 'open' ? 'Resolve' : 'Reopen'"
                        :loading="updatingIds.has(item.id)"
                        class="bg-white dark:bg-neutral-950"
                        @click="emit('toggleStatus', item)"
                    />
                </div>
            </li>
        </ul>
    </section>
</template>
