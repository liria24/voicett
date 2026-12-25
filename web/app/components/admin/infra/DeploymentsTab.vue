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

    <AdminTable v-else>
        <thead>
            <tr>
                <th class="pe-4">Release</th>
                <th class="pe-4">Status</th>
                <th class="hidden pe-4 @lg:table-cell">Commit</th>
                <th class="pe-4 text-right">Deployed</th>
                <th class="text-right">Logs</th>
            </tr>
        </thead>
        <tbody>
            <tr v-for="row in deployments" :key="row.key">
                <td class="py-3 pe-4">
                    <p class="font-medium text-neutral-950 dark:text-white">
                        {{ row.title }}
                    </p>
                    <p class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                        <span class="text-neutral-700 dark:text-neutral-300">
                            {{ row.platformLabel }}
                        </span>
                        <span aria-hidden="true"> · </span>
                        <span>{{ row.meta }}</span>
                    </p>
                </td>
                <td class="whitespace-nowrap py-3 pe-4 text-[13px]/5">
                    <span class="inline-flex items-center gap-1.5">
                        <span
                            class="size-1.5 rounded-full"
                            :class="deploymentStatusDotClass(row.status)"
                        />
                        <span class="text-neutral-800 dark:text-neutral-200">
                            {{ formatDeploymentStatus(row.status) }}
                        </span>
                    </span>
                </td>
                <td class="font-id hidden whitespace-nowrap py-3 pe-4 text-[13px]/5 @lg:table-cell">
                    <a
                        v-if="row.commitUrl && row.commitSha"
                        :href="row.commitUrl"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="text-neutral-700 underline decoration-neutral-300 underline-offset-3 transition-colors hover:text-neutral-950 hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-300 dark:decoration-neutral-700 dark:hover:text-white dark:hover:decoration-white dark:focus-visible:outline-white"
                    >
                        {{ row.commitSha }}
                    </a>
                    <span v-else-if="row.commitSha" class="text-neutral-500 dark:text-neutral-400">
                        {{ row.commitSha }}
                    </span>
                    <span v-else class="text-neutral-500 dark:text-neutral-400">-</span>
                </td>
                <td
                    class="whitespace-nowrap py-3 pe-4 text-right text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                    :title="formatDateTime(row.createdAt, timeZone)"
                >
                    {{ formatRelativeTime(row.createdAt, snapshotNowMs) }}
                </td>
                <td class="whitespace-nowrap py-3 text-right text-[13px]/5">
                    <div
                        v-if="row.platform === 'core'"
                        class="inline-flex items-center justify-end gap-2"
                    >
                        <button
                            type="button"
                            class="touch-target cursor-pointer rounded font-medium text-neutral-700 underline decoration-neutral-300 underline-offset-3 transition-colors hover:text-neutral-950 hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-300 dark:decoration-neutral-700 dark:hover:text-white dark:hover:decoration-white dark:focus-visible:outline-white"
                            @click="emit('inspectLogs', row.id, 'runtime')"
                        >
                            Runtime
                        </button>
                        <span class="text-neutral-300 dark:text-neutral-700" aria-hidden="true">
                            /
                        </span>
                        <button
                            type="button"
                            class="touch-target cursor-pointer rounded font-medium text-neutral-700 underline decoration-neutral-300 underline-offset-3 transition-colors hover:text-neutral-950 hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-300 dark:decoration-neutral-700 dark:hover:text-white dark:hover:decoration-white dark:focus-visible:outline-white"
                            @click="emit('inspectLogs', row.id, 'build')"
                        >
                            Build
                        </button>
                    </div>
                    <span v-else class="text-neutral-500 dark:text-neutral-400">-</span>
                </td>
            </tr>
        </tbody>
    </AdminTable>
</template>
