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

    <div v-else class="overflow-x-auto">
        <table class="w-full text-left text-[14px]">
            <thead>
                <tr
                    class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                >
                    <th class="pb-2.5 pr-4 font-medium">Workflow</th>
                    <th class="pb-2.5 pr-4 font-medium">Status</th>
                    <th class="hidden pb-2.5 pr-4 font-medium sm:table-cell">Branch</th>
                    <th class="hidden pb-2.5 pr-4 text-right font-medium md:table-cell">
                        Duration
                    </th>
                    <th class="pb-2.5 text-right font-medium">Started</th>
                </tr>
            </thead>
            <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <tr v-for="run in ciRuns" :key="run.id">
                    <td class="py-2.5 pr-4">
                        <a
                            v-if="run.url"
                            :href="run.url"
                            target="_blank"
                            rel="noopener noreferrer"
                            class="font-medium text-neutral-950 transition-colors duration-150 hover:underline dark:text-white"
                        >
                            {{ run.name }}
                        </a>
                        <span v-else class="font-medium text-neutral-950 dark:text-white">
                            {{ run.name }}
                        </span>
                        <p class="mt-0.5 text-[13px] text-neutral-500 dark:text-neutral-400">
                            <template v-if="isMultiRepoScope">
                                <span class="text-neutral-700 dark:text-neutral-300">
                                    {{ formatRepoShortName(run.repo) }}
                                </span>
                                <span v-if="run.actor || run.event" aria-hidden="true"> · </span>
                            </template>
                            {{ [run.actor?.login, run.event].filter(Boolean).join(" · ") }}
                        </p>
                    </td>
                    <td class="whitespace-nowrap py-2.5 pr-4 text-[13px]">
                        <span class="inline-flex items-center gap-1.5">
                            <span
                                class="h-1.5 w-1.5 rounded-full"
                                :class="checkDotClass(run.state)"
                            />
                            <span class="text-neutral-800 dark:text-neutral-200">
                                {{ checkStateLabel(run.state) }}
                            </span>
                        </span>
                    </td>
                    <td
                        class="hidden whitespace-nowrap py-2.5 pr-4 font-mono text-[13px] text-neutral-600 sm:table-cell dark:text-neutral-300"
                    >
                        {{ run.branch ?? "-" }}
                        <span v-if="run.sha" class="ml-1 text-neutral-500 dark:text-neutral-400">
                            {{ run.sha.slice(0, 7) }}
                        </span>
                    </td>
                    <td
                        class="hidden whitespace-nowrap py-2.5 pr-4 text-right text-[13px] tabular-nums text-neutral-600 md:table-cell dark:text-neutral-300"
                    >
                        {{
                            typeof run.duration_seconds === "number"
                                ? formatDurationSeconds(run.duration_seconds)
                                : "-"
                        }}
                    </td>
                    <td
                        class="whitespace-nowrap py-2.5 text-right text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ formatRelativeTime(run.started_at, snapshotNowMs) }}
                    </td>
                </tr>
            </tbody>
        </table>
    </div>
</template>
