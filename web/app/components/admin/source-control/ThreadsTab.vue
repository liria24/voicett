<script setup lang="ts">
import type {
    SourceControlSnapshot,
    SourceControlThreadItem,
    SourceControlThreadState,
} from "~~/shared/types/source-control";
import { formatRelativeTime, formatRepoShortName } from "~~/shared/utils/format";

import {
    checkDotClass,
    checkStateLabel,
    safeHexColor,
    visibleThreadLabels,
} from "~/utils/source-control-styles";

defineProps<{
    kind: "pull_requests" | "issues";
    threadState: SourceControlThreadState;
    activeSnapshot: SourceControlSnapshot | null;
    threads: SourceControlThreadItem[];
    pending: boolean;
    loading: boolean;
    errorMessage: string | null;
    isMultiRepoScope: boolean;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    retry: [];
}>();
</script>

<template>
    <div v-if="pending" class="space-y-3" aria-hidden="true">
        <USkeleton v-for="n in 5" :key="n" class="h-14 w-full rounded-lg" />
    </div>

    <AdminEmptyState
        v-else-if="errorMessage && !activeSnapshot"
        :description="errorMessage"
        padding-class="py-14"
        retry-label="Retry"
        :retrying="loading"
        @retry="emit('retry')"
    />

    <AdminEmptyState
        v-else-if="(activeSnapshot !== null && !activeSnapshot.configured) || threads.length === 0"
        figure="branches"
        :figure-label="kind === 'pull_requests' ? 'No pull requests' : 'No issues'"
        :description="
            activeSnapshot !== null && !activeSnapshot.configured
                ? 'Connect a GitHub App to inspect pull requests and issues.'
                : kind === 'pull_requests'
                  ? `No ${threadState} pull requests in this scope.`
                  : `No ${threadState} issues in this scope.`
        "
        padding-class="py-12"
    />

    <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
        <li
            v-for="thread in threads"
            :key="`${thread.repo}:${thread.kind}:${thread.number}`"
            class="flex flex-col justify-between gap-2 py-3.5 first:pt-0 last:pb-0 sm:flex-row sm:items-center sm:gap-4"
        >
            <div class="min-w-0 flex-1">
                <div class="flex items-center gap-2">
                    <UIcon
                        :name="
                            thread.kind === 'pull_request'
                                ? thread.state === 'merged'
                                    ? 'i-ph-git-merge'
                                    : 'i-ph-git-pull-request'
                                : 'i-ph-record'
                        "
                        class="size-4 shrink-0"
                        :class="
                            thread.state === 'merged'
                                ? 'text-violet-500'
                                : thread.is_draft
                                  ? 'text-neutral-500 dark:text-neutral-400'
                                  : thread.state === 'open'
                                    ? 'text-emerald-500'
                                    : 'text-neutral-500 dark:text-neutral-400'
                        "
                    />
                    <a
                        v-if="thread.url"
                        :href="thread.url"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="truncate text-[14px]/5 font-medium text-neutral-950 underline decoration-neutral-300 underline-offset-3 transition-colors hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:decoration-neutral-700 dark:hover:decoration-white dark:focus-visible:outline-white"
                    >
                        {{ thread.title }}
                    </a>
                    <span
                        v-else
                        class="truncate text-[14px]/5 font-medium text-neutral-950 dark:text-white"
                    >
                        {{ thread.title }}
                    </span>
                    <span
                        v-if="thread.is_draft"
                        class="shrink-0 whitespace-nowrap text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                    >
                        (Draft)
                    </span>
                </div>

                <div
                    class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 ps-6 text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    <span class="font-id whitespace-nowrap text-neutral-700 dark:text-neutral-300">
                        {{
                            isMultiRepoScope
                                ? `${formatRepoShortName(thread.repo)}#${thread.number}`
                                : `#${thread.number}`
                        }}
                    </span>
                    <template v-if="thread.author">
                        <span aria-hidden="true">·</span>
                        <span>{{ thread.author.login }}</span>
                    </template>
                    <template v-if="thread.is_dependency_pr">
                        <span aria-hidden="true">·</span>
                        <span class="text-amber-700 dark:text-amber-400">Dependencies</span>
                    </template>
                    <template v-if="thread.head_branch && thread.base_branch">
                        <span aria-hidden="true">·</span>
                        <span class="font-id max-w-60 truncate text-[13px]/5">
                            {{ thread.head_branch }} → {{ thread.base_branch }}
                        </span>
                    </template>
                    <template v-for="label in visibleThreadLabels(thread)" :key="label.name">
                        <span aria-hidden="true">·</span>
                        <span class="inline-flex items-center gap-1">
                            <span
                                v-if="safeHexColor(label.color)"
                                class="size-1.5 rounded-full"
                                :style="{ backgroundColor: safeHexColor(label.color) }"
                            />
                            <span>{{ label.name }}</span>
                        </span>
                    </template>
                    <span aria-hidden="true">·</span>
                    <span class="whitespace-nowrap">
                        {{
                            formatRelativeTime(
                                thread.updated_at ?? thread.created_at,
                                snapshotNowMs,
                            )
                        }}
                    </span>
                </div>
            </div>

            <div
                v-if="thread.checks"
                class="flex shrink-0 items-center gap-1.5 whitespace-nowrap ps-6 text-[13px]/5 text-neutral-600 sm:ps-0 dark:text-neutral-300"
            >
                <span class="size-1.5 rounded-full" :class="checkDotClass(thread.checks.state)" />
                <span>{{ checkStateLabel(thread.checks.state) }}</span>
                <span
                    v-if="typeof thread.checks.total === 'number' && thread.checks.total > 0"
                    class="tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    ({{ thread.checks.total }})
                </span>
            </div>
        </li>
    </ul>
</template>
