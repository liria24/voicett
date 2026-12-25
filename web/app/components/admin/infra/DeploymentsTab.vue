<script setup lang="ts">
import type { InfraLogType } from "~~/shared/types/infra";
import { formatDateTime, formatDeploymentStatus, formatRelativeTime } from "~~/shared/utils/format";

import type { UnifiedDeploymentRow } from "~/composables/useInfraData";
import { deploymentStatusDotClass } from "~/utils/infra-styles";

defineProps<{
    deployments: readonly UnifiedDeploymentRow[];
    pending: boolean;
    timeZone: string;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    inspectLogs: [deploymentId: string, logType: InfraLogType];
}>();
</script>

<template>
    <div v-if="pending" class="space-y-3" aria-hidden="true">
        <USkeleton v-for="n in 6" :key="n" class="h-11 w-full rounded" />
    </div>

    <AdminEmptyState
        v-else-if="deployments.length === 0"
        figure="rebuild"
        figure-label="No deployments"
        description="No recent deployments found in this scope."
        padding-class="py-12"
    />

    <div v-else class="overflow-x-auto">
        <table class="w-full text-left text-[14px]">
            <thead>
                <tr
                    class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                >
                    <th class="pb-2.5 pr-4 font-medium">Release</th>
                    <th class="whitespace-nowrap pb-2.5 pr-4 font-medium">Status</th>
                    <th class="hidden whitespace-nowrap pb-2.5 pr-4 font-medium sm:table-cell">
                        Commit
                    </th>
                    <th class="whitespace-nowrap pb-2.5 pr-4 text-right font-medium">Deployed</th>
                    <th class="whitespace-nowrap pb-2.5 text-right font-medium">Logs</th>
                </tr>
            </thead>
            <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <tr v-for="row in deployments" :key="row.key">
                    <td class="py-3 pr-4">
                        <p class="font-medium text-neutral-950 dark:text-white">
                            {{ row.title }}
                        </p>
                        <p class="mt-0.5 text-[13px] text-neutral-500 dark:text-neutral-400">
                            <span class="text-neutral-700 dark:text-neutral-300">
                                {{ row.platformLabel }}
                            </span>
                            <span aria-hidden="true"> · </span>
                            <span>{{ row.meta }}</span>
                        </p>
                    </td>
                    <td class="whitespace-nowrap py-3 pr-4 text-[13px]">
                        <span class="inline-flex items-center gap-1.5">
                            <span
                                class="h-1.5 w-1.5 rounded-full"
                                :class="deploymentStatusDotClass(row.status)"
                            />
                            <span class="text-neutral-800 dark:text-neutral-200">
                                {{ formatDeploymentStatus(row.status) }}
                            </span>
                        </span>
                    </td>
                    <td
                        class="hidden whitespace-nowrap py-3 pr-4 font-mono text-[13px] sm:table-cell"
                    >
                        <a
                            v-if="row.commitUrl && row.commitSha"
                            :href="row.commitUrl"
                            target="_blank"
                            rel="noopener noreferrer"
                            class="text-neutral-700 transition-colors duration-150 hover:text-neutral-950 hover:underline dark:text-neutral-300 dark:hover:text-white"
                        >
                            {{ row.commitSha }}
                        </a>
                        <span
                            v-else-if="row.commitSha"
                            class="text-neutral-500 dark:text-neutral-400"
                        >
                            {{ row.commitSha }}
                        </span>
                        <span v-else class="text-neutral-400 dark:text-neutral-600">-</span>
                    </td>
                    <td
                        class="whitespace-nowrap py-3 pr-4 text-right text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                        :title="formatDateTime(row.createdAt, timeZone)"
                    >
                        {{ formatRelativeTime(row.createdAt, snapshotNowMs) }}
                    </td>
                    <td class="whitespace-nowrap py-3 text-right text-[13px]">
                        <div
                            v-if="row.platform === 'core'"
                            class="inline-flex items-center justify-end gap-2"
                        >
                            <button
                                type="button"
                                class="cursor-pointer font-medium text-neutral-700 transition-colors duration-150 hover:text-neutral-950 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-900 dark:text-neutral-300 dark:hover:text-white dark:focus-visible:ring-white"
                                @click="emit('inspectLogs', row.id, 'runtime')"
                            >
                                Runtime
                            </button>
                            <span class="text-neutral-300 dark:text-neutral-700" aria-hidden="true">
                                /
                            </span>
                            <button
                                type="button"
                                class="cursor-pointer font-medium text-neutral-700 transition-colors duration-150 hover:text-neutral-950 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-900 dark:text-neutral-300 dark:hover:text-white dark:focus-visible:ring-white"
                                @click="emit('inspectLogs', row.id, 'build')"
                            >
                                Build
                            </button>
                        </div>
                        <span v-else class="text-neutral-400 dark:text-neutral-600">-</span>
                    </td>
                </tr>
            </tbody>
        </table>
    </div>
</template>
