<script setup lang="ts">
import type {
    SecurityScannerStatus,
    SourceControlSecurityAlert,
    SourceControlSnapshot,
} from "~~/shared/types/source-control";
import {
    formatPackageEcosystem,
    formatRelativeTime,
    formatRepoShortName,
    formatSecuritySeverity,
    formatSecuritySource,
} from "~~/shared/utils/format";

import {
    scannerDotClass,
    severityDotClass,
    severityTextClass,
} from "~/utils/source-control-styles";

defineProps<{
    scanners: SecurityScannerStatus[];
    alerts: SourceControlSecurityAlert[];
    openSnapshot: SourceControlSnapshot | null;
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
    <div
        v-if="scanners.length > 0"
        class="mb-3.5 flex flex-wrap items-center gap-x-4 gap-y-1.5 border-b border-neutral-100 pb-3.5 text-[13px]/5 text-neutral-600 dark:border-neutral-900 dark:text-neutral-300"
    >
        <UTooltip
            v-for="scanner in scanners"
            :key="scanner.source"
            :text="
                scanner.detail ?? `${formatSecuritySource(scanner.source)}: ${scanner.count} open`
            "
        >
            <span class="inline-flex items-center gap-1.5 whitespace-nowrap tabular-nums">
                <span class="size-1.5 rounded-full" :class="scannerDotClass(scanner.status)" />
                <span>{{ formatSecuritySource(scanner.source) }}</span>
                <span class="text-neutral-500 dark:text-neutral-400">
                    {{ scanner.status === "ok" ? scanner.count : "-" }}
                </span>
            </span>
        </UTooltip>
    </div>

    <div v-if="pending" class="space-y-3" aria-hidden="true">
        <USkeleton v-for="n in 4" :key="n" class="h-14 w-full rounded-lg" />
    </div>

    <AdminEmptyState
        v-else-if="errorMessage && !openSnapshot && alerts.length === 0"
        :description="errorMessage"
        padding-class="py-14"
        retry-label="Retry"
        :retrying="loading"
        @retry="emit('retry')"
    />

    <AdminEmptyState
        v-else-if="alerts.length === 0"
        figure="padlock"
        figure-label="No security alerts"
        :description="
            openSnapshot !== null && !openSnapshot.configured
                ? 'Connect a GitHub App to inspect security alerts.'
                : 'No matching security alerts in this scope.'
        "
        padding-class="py-12"
    />

    <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
        <li
            v-for="alert in alerts"
            :key="alert.id"
            class="flex flex-col justify-between gap-2 py-3.5 first:pt-0 last:pb-0 sm:flex-row sm:items-start sm:gap-4"
        >
            <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-baseline gap-2">
                    <span
                        class="inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap text-[13px]/5"
                        :class="severityTextClass(alert.severity)"
                    >
                        <span
                            class="size-1.5 rounded-full"
                            :class="severityDotClass(alert.severity)"
                        />
                        <span>{{ formatSecuritySeverity(alert.severity) }}</span>
                    </span>
                    <a
                        v-if="alert.url"
                        :href="alert.url"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="text-[14px]/5 font-medium text-neutral-950 underline decoration-neutral-300 underline-offset-3 transition-colors hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:decoration-neutral-700 dark:hover:decoration-white dark:focus-visible:outline-white"
                    >
                        {{ alert.title }}
                    </a>
                    <span v-else class="text-[14px]/5 font-medium text-neutral-950 dark:text-white">
                        {{ alert.title }}
                    </span>
                </div>

                <div
                    class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    <template v-if="isMultiRepoScope && alert.repo">
                        <span class="font-medium text-neutral-700 dark:text-neutral-300">
                            {{ formatRepoShortName(alert.repo) }}
                        </span>
                        <span aria-hidden="true">·</span>
                    </template>
                    <span>{{ formatSecuritySource(alert.source) }}</span>
                    <template v-if="alert.package_name">
                        <span aria-hidden="true">·</span>
                        <span class="font-id text-neutral-700 dark:text-neutral-300">
                            {{ alert.package_name }}
                        </span>
                    </template>
                    <template v-if="alert.ecosystem">
                        <span>{{ formatPackageEcosystem(alert.ecosystem) }}</span>
                    </template>
                    <template v-if="alert.installed_version">
                        <span aria-hidden="true">·</span>
                        <span class="font-id whitespace-nowrap">{{ alert.installed_version }}</span>
                    </template>
                    <template v-if="alert.fixed_version">
                        <span aria-hidden="true">→</span>
                        <span
                            class="font-id whitespace-nowrap font-medium text-emerald-700 dark:text-emerald-400"
                        >
                            fix {{ alert.fixed_version }}
                        </span>
                    </template>
                    <template v-if="alert.advisory_ids.length > 0">
                        <span aria-hidden="true">·</span>
                        <span class="font-id text-[12px]/4">
                            {{ alert.advisory_ids.slice(0, 2).join(", ") }}
                        </span>
                    </template>
                </div>
            </div>

            <span
                v-if="alert.created_at"
                class="shrink-0 whitespace-nowrap text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
            >
                {{ formatRelativeTime(alert.created_at, snapshotNowMs) }}
            </span>
        </li>
    </ul>
</template>
