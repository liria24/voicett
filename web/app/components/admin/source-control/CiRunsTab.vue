<script setup lang="ts">
import type { SourceControlCiRunItem, SourceControlSnapshot } from "~~/shared/types/source-control";
import {
    formatDurationSeconds,
    formatRelativeTime,
    formatRepoShortName,
} from "~~/shared/utils/format";

import { checkDotClass, checkStateLabel } from "~/utils/source-control-styles";

defineProps<{
    openSnapshot: SourceControlSnapshot | null;
    ciRuns: SourceControlCiRunItem[];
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
        <USkeleton v-for="n in 5" :key="n" class="h-10 w-full rounded" />
    </div>

    <AdminEmptyState
        v-else-if="errorMessage && !openSnapshot"
        :description="errorMessage"
        padding-class="py-14"
        retry-label="Retry"
        :retrying="loading"
        @retry="emit('retry')"
    />

    <AdminEmptyState
        v-else-if="(openSnapshot !== null && !openSnapshot.configured) || ciRuns.length === 0"
        figure="terminal"
        figure-label="No recent CI runs"
        :description="
            openSnapshot !== null && !openSnapshot.configured
                ? 'Connect a GitHub App to view workflow runs.'
                : 'No recent CI runs in this scope.'
        "
        padding-class="py-12"
    />

    <AdminTable v-else>
        <thead>
            <tr>
                <th class="pe-4">Workflow</th>
                <th class="pe-4">Status</th>
                <th class="hidden pe-4 @lg:table-cell">Branch</th>
                <th class="hidden pe-4 text-right @xl:table-cell">Duration</th>
                <th class="text-right">Started</th>
            </tr>
        </thead>
        <tbody>
            <tr v-for="run in ciRuns" :key="run.id">
                <td class="py-3 pe-4">
                    <a
                        v-if="run.url"
                        :href="run.url"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="font-medium text-neutral-950 underline decoration-neutral-300 underline-offset-3 transition-colors hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:decoration-neutral-700 dark:hover:decoration-white dark:focus-visible:outline-white"
                    >
                        {{ run.name }}
                    </a>
                    <span v-else class="font-medium text-neutral-950 dark:text-white">
                        {{ run.name }}
                    </span>
                    <p class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                        <template v-if="isMultiRepoScope">
                            <span class="text-neutral-700 dark:text-neutral-300">
                                {{ formatRepoShortName(run.repo) }}
                            </span>
                            <span v-if="run.actor || run.event" aria-hidden="true"> · </span>
                        </template>
                        {{ [run.actor?.login, run.event].filter(Boolean).join(" · ") }}
                    </p>
                </td>
                <td class="whitespace-nowrap py-3 pe-4 text-[13px]/5">
                    <span class="inline-flex items-center gap-1.5">
                        <span class="size-1.5 rounded-full" :class="checkDotClass(run.state)" />
                        <span class="text-neutral-800 dark:text-neutral-200">
                            {{ checkStateLabel(run.state) }}
                        </span>
                    </span>
                </td>
                <td
                    class="font-id hidden whitespace-nowrap py-3 pe-4 text-[13px]/5 text-neutral-600 @lg:table-cell dark:text-neutral-300"
                >
                    {{ run.branch ?? "-" }}
                    <span v-if="run.sha" class="ms-1.5 text-neutral-500 dark:text-neutral-400">
                        {{ run.sha.slice(0, 7) }}
                    </span>
                </td>
                <td
                    class="hidden whitespace-nowrap py-3 pe-4 text-right text-[13px]/5 tabular-nums text-neutral-600 @xl:table-cell dark:text-neutral-300"
                >
                    {{
                        typeof run.duration_seconds === "number"
                            ? formatDurationSeconds(run.duration_seconds)
                            : "-"
                    }}
                </td>
                <td
                    class="whitespace-nowrap py-3 text-right text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    {{ formatRelativeTime(run.started_at, snapshotNowMs) }}
                </td>
            </tr>
        </tbody>
    </AdminTable>
</template>
