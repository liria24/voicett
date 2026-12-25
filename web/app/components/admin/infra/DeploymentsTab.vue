<script setup lang="ts">
import type { InfraLogType, InfraScope } from "~~/shared/types/infra";
import {
    formatDateTime,
    formatDeploymentStatus,
    formatNumber,
    formatRelativeTime,
} from "~~/shared/utils/format";

import { INFRA_SCOPE_OPTIONS } from "~/composables/useInfraData";
import type { UnifiedDeploymentRow } from "~/composables/useInfraData";
import { deploymentStatusDotClass } from "~/utils/infra-styles";

const props = defineProps<{
    deployments: readonly UnifiedDeploymentRow[];
    totalCount: number;
    filter: InfraScope;
    pending: boolean;
    timeZone: string;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    "update:filter": [value: InfraScope];
    inspectLogs: [deploymentId: string, logType: InfraLogType];
}>();

const countLabel = computed(() => {
    const shown = props.deployments.length;
    if (props.filter !== "all" && props.totalCount > shown) {
        return `${formatNumber(shown)} of ${formatNumber(props.totalCount)} releases`;
    }
    return `${formatNumber(shown)} ${shown === 1 ? "release" : "releases"}`;
});
</script>

<template>
    <div class="flex flex-1 flex-col">
        <!-- Local Platform Filter Toolbar (only where Core/Web filtering applies) -->
        <div
            class="flex flex-wrap items-center justify-between gap-2.5 border-b border-neutral-200 bg-white px-4 py-2.5 sm:px-6 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="flex items-center gap-3">
                <SegmentedControl
                    :model-value="filter"
                    :options="INFRA_SCOPE_OPTIONS"
                    label="Filter deployments by platform"
                    size="sm"
                    @update:model-value="emit('update:filter', $event)"
                />
                <span
                    v-if="!pending"
                    class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    {{ countLabel }}
                </span>
            </div>
        </div>

        <div v-if="pending" class="flex-1 space-y-3 px-4 py-4 sm:px-6" aria-hidden="true">
            <USkeleton v-for="n in 6" :key="n" class="h-11 w-full rounded" />
        </div>

        <AdminEmptyState
            v-else-if="deployments.length === 0"
            figure="rebuild"
            figure-label="No deployments"
            :description="
                filter !== 'all' && totalCount > 0
                    ? `No recent ${filter === 'core' ? 'Core' : 'Web'} deployments found.`
                    : 'No recent deployments found.'
            "
            padding-class="py-12"
            class="flex-1"
        >
            <template v-if="filter !== 'all' && totalCount > 0" #actions>
                <UButton
                    color="neutral"
                    variant="outline"
                    size="sm"
                    label="Show all releases"
                    @click="emit('update:filter', 'all')"
                />
            </template>
        </AdminEmptyState>

        <div v-else class="@container flex-1 overflow-x-auto">
            <table class="w-full border-collapse text-left text-[13px]/5">
                <thead>
                    <tr class="border-b border-neutral-200 dark:border-neutral-800">
                        <th
                            class="text-micro whitespace-nowrap py-2.5 ps-4 pe-4 text-neutral-500 sm:ps-6 dark:text-neutral-400"
                        >
                            Release
                        </th>
                        <th
                            class="text-micro whitespace-nowrap py-2.5 pe-4 text-neutral-500 dark:text-neutral-400"
                        >
                            Status
                        </th>
                        <th
                            class="text-micro hidden whitespace-nowrap py-2.5 pe-4 text-neutral-500 @lg:table-cell dark:text-neutral-400"
                        >
                            Commit
                        </th>
                        <th
                            class="text-micro whitespace-nowrap py-2.5 pe-4 text-right text-neutral-500 dark:text-neutral-400"
                        >
                            Deployed
                        </th>
                        <th
                            class="text-micro whitespace-nowrap py-2.5 pe-4 text-right text-neutral-500 sm:pe-6 dark:text-neutral-400"
                        >
                            Logs
                        </th>
                    </tr>
                </thead>
                <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                    <tr
                        v-for="row in deployments"
                        :key="row.key"
                        class="transition-colors hover:bg-neutral-50 dark:hover:bg-neutral-900/50"
                    >
                        <td class="py-3 ps-4 pe-4 sm:ps-6">
                            <p class="font-medium text-neutral-950 dark:text-white">
                                {{ row.title }}
                            </p>
                            <p
                                class="mt-0.5 flex flex-wrap items-center gap-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                <span
                                    class="font-id inline-flex items-center rounded border border-neutral-200 px-1.5 py-0.5 text-[10px]/3 text-neutral-600 dark:border-neutral-800 dark:text-neutral-400"
                                >
                                    {{ row.platform === "core" ? "Core" : "Web" }}
                                </span>
                                <span>{{ row.meta }}</span>
                            </p>
                        </td>
                        <td class="whitespace-nowrap py-3 pe-4">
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
                        <td class="font-id hidden whitespace-nowrap py-3 pe-4 @lg:table-cell">
                            <a
                                v-if="row.commitUrl && row.commitSha"
                                :href="row.commitUrl"
                                target="_blank"
                                rel="noopener noreferrer"
                                class="text-neutral-700 underline decoration-neutral-300 underline-offset-3 transition-colors hover:text-neutral-950 hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-300 dark:decoration-neutral-700 dark:hover:text-white dark:hover:decoration-white dark:focus-visible:outline-white"
                            >
                                {{ row.commitSha }}
                            </a>
                            <span
                                v-else-if="row.commitSha"
                                class="text-neutral-500 dark:text-neutral-400"
                            >
                                {{ row.commitSha }}
                            </span>
                            <span v-else class="text-neutral-500 dark:text-neutral-400">-</span>
                        </td>
                        <td
                            class="whitespace-nowrap py-3 pe-4 text-right tabular-nums text-neutral-500 dark:text-neutral-400"
                            :title="formatDateTime(row.createdAt, timeZone)"
                        >
                            {{ formatRelativeTime(row.createdAt, snapshotNowMs) }}
                        </td>
                        <td class="whitespace-nowrap py-3 pe-4 text-right sm:pe-6">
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
                                <span
                                    class="text-neutral-300 dark:text-neutral-700"
                                    aria-hidden="true"
                                >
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
            </table>
        </div>
    </div>
</template>
