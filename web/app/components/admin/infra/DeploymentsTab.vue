<script setup lang="ts">
import type { InfraLogType } from "~~/shared/types/infra";
import {
    formatDateTime,
    formatDeploymentStatus,
    formatNumber,
    formatRelativeTime,
} from "~~/shared/utils/format";

import type { UnifiedDeploymentRow } from "~/composables/useInfraData";
import { deploymentStatusDotClass } from "~/utils/infra-styles";

const DEFAULT_HISTORY_LIMIT = 5;

const props = defineProps<{
    coreDeployments: readonly UnifiedDeploymentRow[];
    webDeployments: readonly UnifiedDeploymentRow[];
    coreSubtitle: string;
    webSubtitle: string;
    coreConfigured: boolean;
    webConfigured: boolean;
    pending: boolean;
    timeZone: string;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    inspectLogs: [deploymentId: string, logType: InfraLogType];
}>();

const showAllCore = ref(false);
const showAllWeb = ref(false);

interface DeploymentColumn {
    key: "core" | "web";
    title: string;
    subtitle: string;
    configured: boolean;
    total: number;
    current: UnifiedDeploymentRow | null;
    history: readonly UnifiedDeploymentRow[];
    visibleHistory: readonly UnifiedDeploymentRow[];
    hiddenCount: number;
    showAll: boolean;
    toggleShowAll: () => void;
}

function isLiveStatus(status: string): boolean {
    const upper = status.toUpperCase();
    return upper === "SUCCESS" || upper === "ACTIVE" || upper === "RUNNING";
}

function isFailedStatus(status: string): boolean {
    const upper = status.toUpperCase();
    return upper === "FAILED" || upper === "CRASHED";
}

function currentStatusTextClass(status: string): string {
    if (isLiveStatus(status)) {
        return "text-emerald-700 dark:text-emerald-400";
    }
    if (isFailedStatus(status)) {
        return "text-rose-700 dark:text-rose-400";
    }
    return "text-amber-700 dark:text-amber-400";
}

function currentStatusLabel(status: string): string {
    if (isLiveStatus(status)) {
        return "Current · Live";
    }
    return `Current · ${formatDeploymentStatus(status)}`;
}

const columns = computed<DeploymentColumn[]>(() => {
    const buildColumn = (opts: {
        key: "core" | "web";
        title: string;
        subtitle: string;
        configured: boolean;
        rows: readonly UnifiedDeploymentRow[];
        expanded: Ref<boolean>;
    }): DeploymentColumn => {
        const current = opts.rows[0] ?? null;
        const history = opts.rows.slice(1);
        const visibleHistory = opts.expanded.value
            ? history
            : history.slice(0, DEFAULT_HISTORY_LIMIT);
        return {
            key: opts.key,
            title: opts.title,
            subtitle: opts.subtitle,
            configured: opts.configured,
            total: opts.rows.length,
            current,
            history,
            visibleHistory,
            hiddenCount: Math.max(0, history.length - visibleHistory.length),
            showAll: opts.expanded.value,
            toggleShowAll: () => {
                opts.expanded.value = !opts.expanded.value;
            },
        };
    };

    return [
        buildColumn({
            key: "core",
            title: "Core",
            subtitle: props.coreSubtitle,
            configured: props.coreConfigured,
            rows: props.coreDeployments,
            expanded: showAllCore,
        }),
        buildColumn({
            key: "web",
            title: "Web",
            subtitle: props.webSubtitle,
            configured: props.webConfigured,
            rows: props.webDeployments,
            expanded: showAllWeb,
        }),
    ];
});
</script>

<template>
    <div
        v-if="pending"
        class="grid flex-1 grid-cols-1 xl:grid-cols-2 xl:divide-x xl:divide-neutral-200 dark:xl:divide-neutral-800"
        aria-hidden="true"
    >
        <div v-for="col in 2" :key="col" class="space-y-4 p-5 sm:p-6">
            <USkeleton class="h-5 w-44 rounded" />
            <USkeleton class="h-36 w-full rounded-xl" />
            <div class="space-y-2 pt-2">
                <USkeleton v-for="n in 4" :key="n" class="h-7 w-full rounded" />
            </div>
        </div>
    </div>

    <div
        v-else
        class="grid flex-1 grid-cols-1 divide-y divide-neutral-200 xl:grid-cols-2 xl:divide-x xl:divide-y-0 dark:divide-neutral-800"
    >
        <section
            v-for="col in columns"
            :key="col.key"
            class="flex min-w-0 flex-col p-5 sm:p-6"
            :aria-label="`${col.title} deployments`"
        >
            <!-- Column Header -->
            <div class="mb-4 flex items-baseline justify-between gap-3">
                <div class="flex min-w-0 items-baseline gap-2.5">
                    <h2 class="text-[15px]/6 font-semibold text-neutral-950 dark:text-white">
                        {{ col.title }}
                    </h2>
                    <span class="truncate text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                        {{ col.subtitle }}
                    </span>
                </div>
                <span
                    class="font-mono shrink-0 text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    {{ formatNumber(col.total) }}
                    {{ col.total === 1 ? "release" : "releases" }}
                </span>
            </div>

            <AdminEmptyState
                v-if="!col.current"
                figure="rebuild"
                :figure-label="`No ${col.title} deployments`"
                :description="
                    !col.configured
                        ? `${col.title} deployment metadata is not configured.`
                        : `No recent ${col.title} deployments found.`
                "
                padding-class="py-12"
            />

            <template v-else>
                <!-- Prominent Current Deployment Card -->
                <div
                    class="rounded-xl border border-neutral-200 bg-neutral-50/60 p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-900/40"
                >
                    <div class="flex items-center justify-between gap-3">
                        <span
                            class="inline-flex items-center gap-2 text-[12px]/4 font-semibold"
                            :class="currentStatusTextClass(col.current.status)"
                        >
                            <span
                                class="size-2 shrink-0 rounded-full"
                                :class="deploymentStatusDotClass(col.current.status)"
                                aria-hidden="true"
                            />
                            <span>{{ currentStatusLabel(col.current.status) }}</span>
                        </span>
                        <span
                            class="font-mono whitespace-nowrap text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                            :title="formatDateTime(col.current.createdAt, timeZone)"
                        >
                            Deployed {{ formatRelativeTime(col.current.createdAt, snapshotNowMs) }}
                        </span>
                    </div>

                    <p
                        class="mt-2.5 text-[15px]/5.5 font-semibold text-neutral-950 dark:text-white"
                    >
                        {{ col.current.title }}
                    </p>

                    <div
                        class="font-mono mt-2 flex flex-wrap items-center gap-x-2.5 gap-y-1 text-[12px]/4.5 tabular-nums text-neutral-600 dark:text-neutral-300"
                    >
                        <span v-if="col.current.commitSha" class="inline-flex items-center gap-1">
                            <UIcon
                                name="i-ph-git-commit"
                                class="size-3.5 text-neutral-400 dark:text-neutral-500"
                                aria-hidden="true"
                            />
                            <a
                                v-if="col.current.commitUrl"
                                :href="col.current.commitUrl"
                                target="_blank"
                                rel="noopener noreferrer"
                                class="underline decoration-neutral-300 underline-offset-3 transition-colors hover:text-neutral-950 hover:decoration-neutral-950 dark:decoration-neutral-700 dark:hover:text-white dark:hover:decoration-white"
                            >
                                {{ col.current.commitSha }}
                            </a>
                            <span v-else>{{ col.current.commitSha }}</span>
                        </span>
                        <span
                            v-if="col.current.commitSha && col.current.meta"
                            class="text-neutral-400 dark:text-neutral-600"
                            aria-hidden="true"
                        >
                            ·
                        </span>
                        <span class="text-neutral-500 dark:text-neutral-400">
                            {{ col.current.meta }}
                        </span>
                    </div>

                    <div
                        class="mt-3.5 flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-t border-neutral-200/80 pt-3 text-[12px]/4 dark:border-neutral-800/80"
                    >
                        <span class="font-mono tabular-nums text-neutral-500 dark:text-neutral-400">
                            {{ formatDateTime(col.current.createdAt, timeZone) }}
                        </span>

                        <div v-if="col.key === 'core'" class="flex shrink-0 items-center gap-2.5">
                            <button
                                type="button"
                                class="cursor-pointer rounded font-medium text-neutral-950 underline decoration-neutral-300 underline-offset-3 transition-colors hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:decoration-neutral-700 dark:hover:decoration-white dark:focus-visible:outline-white"
                                @click="emit('inspectLogs', col.current.id, 'runtime')"
                            >
                                Runtime logs
                            </button>
                            <span class="text-neutral-300 dark:text-neutral-700" aria-hidden="true">
                                /
                            </span>
                            <button
                                type="button"
                                class="cursor-pointer rounded text-neutral-500 underline decoration-neutral-300 underline-offset-3 transition-colors hover:text-neutral-950 hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:decoration-neutral-700 dark:hover:text-white dark:hover:decoration-white dark:focus-visible:outline-white"
                                @click="emit('inspectLogs', col.current.id, 'build')"
                            >
                                Build
                            </button>
                        </div>

                        <span v-else class="font-mono text-neutral-500 dark:text-neutral-400">
                            Production edge
                        </span>
                    </div>
                </div>

                <!-- Subdued History List -->
                <div v-if="col.history.length > 0" class="mt-6">
                    <div class="mb-2 flex items-baseline justify-between gap-2">
                        <span class="text-micro text-neutral-500 dark:text-neutral-400">
                            History
                        </span>
                        <span
                            class="font-mono text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ formatNumber(col.history.length) }} previous
                        </span>
                    </div>

                    <ul
                        class="divide-y divide-neutral-100 border-t border-neutral-100 dark:divide-neutral-900 dark:border-neutral-900"
                    >
                        <li
                            v-for="row in col.visibleHistory"
                            :key="row.key"
                            class="group flex items-center justify-between gap-3 py-2 text-[12.5px]/4.5 text-neutral-500 dark:text-neutral-400"
                        >
                            <div class="flex min-w-0 items-center gap-2">
                                <span
                                    class="size-1.5 shrink-0 rounded-full"
                                    :class="
                                        isFailedStatus(row.status)
                                            ? 'bg-rose-500'
                                            : 'bg-neutral-300 dark:bg-neutral-700'
                                    "
                                    :title="formatDeploymentStatus(row.status)"
                                    aria-hidden="true"
                                />
                                <a
                                    v-if="row.commitUrl && row.commitSha"
                                    :href="row.commitUrl"
                                    target="_blank"
                                    rel="noopener noreferrer"
                                    class="font-mono shrink-0 text-[12px]/4 text-neutral-500 underline decoration-neutral-200 underline-offset-2 transition-colors hover:text-neutral-900 dark:text-neutral-400 dark:decoration-neutral-800 dark:hover:text-neutral-200"
                                >
                                    {{ row.commitSha }}
                                </a>
                                <code
                                    v-else-if="row.commitSha"
                                    class="font-mono shrink-0 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ row.commitSha }}
                                </code>
                                <span
                                    class="min-w-0 truncate text-neutral-600 dark:text-neutral-400"
                                    :title="row.title"
                                >
                                    {{ row.title }}
                                </span>
                                <span
                                    v-if="isFailedStatus(row.status)"
                                    class="shrink-0 text-[11px]/4 font-medium text-rose-600 dark:text-rose-400"
                                >
                                    {{ formatDeploymentStatus(row.status) }}
                                </span>
                            </div>

                            <div class="flex shrink-0 items-center gap-2.5">
                                <button
                                    v-if="col.key === 'core'"
                                    type="button"
                                    class="cursor-pointer rounded text-[11.5px]/4 text-neutral-400 transition-colors hover:text-neutral-900 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-500 dark:hover:text-neutral-200 dark:focus-visible:outline-white"
                                    :aria-label="`View logs for deployment ${row.commitSha ?? row.id.slice(0, 8)}`"
                                    @click="emit('inspectLogs', row.id, 'runtime')"
                                >
                                    Logs
                                </button>
                                <span
                                    class="font-mono whitespace-nowrap text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                                    :title="formatDateTime(row.createdAt, timeZone)"
                                >
                                    {{ formatRelativeTime(row.createdAt, snapshotNowMs) }}
                                </span>
                            </div>
                        </li>
                    </ul>

                    <button
                        v-if="col.history.length > DEFAULT_HISTORY_LIMIT"
                        type="button"
                        class="mt-2 cursor-pointer rounded text-[12px]/4 text-neutral-500 transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:hover:text-white dark:focus-visible:outline-white"
                        @click="col.toggleShowAll()"
                    >
                        {{
                            col.showAll
                                ? "Show fewer"
                                : `Show ${formatNumber(col.hiddenCount)} older ${col.hiddenCount === 1 ? "deployment" : "deployments"}`
                        }}
                    </button>
                </div>
            </template>
        </section>
    </div>
</template>
