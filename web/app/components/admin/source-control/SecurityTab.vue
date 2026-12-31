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

import { scannerDotClass, severityBadgeClass } from "~/utils/source-control-styles";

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
        class="space-y-2 border-b border-neutral-200/80 py-3 dark:border-neutral-800/80"
    >
        <UTooltip
            v-for="scanner in scanners"
            :key="scanner.source"
            :text="
                scanner.detail ?? `${formatSecuritySource(scanner.source)}: ${scanner.count} open`
            "
        >
            <div class="flex items-center justify-between gap-2 text-[12.5px]/5">
                <span
                    class="inline-flex min-w-0 items-center gap-2 text-neutral-700 dark:text-neutral-300"
                >
                    <span
                        class="size-1.5 shrink-0 rounded-full"
                        :class="scannerDotClass(scanner.status)"
                        aria-hidden="true"
                    />
                    <span class="truncate">{{ formatSecuritySource(scanner.source) }}</span>
                </span>
                <span
                    class="font-mono shrink-0 text-[12px]/4 tabular-nums"
                    :class="
                        scanner.status === 'ok' && scanner.count > 0
                            ? 'font-medium text-amber-700 dark:text-amber-400'
                            : 'text-neutral-500 dark:text-neutral-400'
                    "
                >
                    <template v-if="scanner.status === 'ok'">
                        {{ scanner.count }} {{ scanner.count === 1 ? "alert" : "alerts" }}
                    </template>
                    <template v-else>—</template>
                </span>
            </div>
        </UTooltip>
    </div>

    <div class="pt-4">
        <p class="text-micro mb-2.5 text-neutral-500 dark:text-neutral-400">Advisories</p>

        <div v-if="pending" class="space-y-2.5" aria-hidden="true">
            <USkeleton v-for="n in 3" :key="n" class="h-20 w-full rounded-xl" />
        </div>

        <AdminEmptyState
            v-else-if="errorMessage && !openSnapshot && alerts.length === 0"
            :description="errorMessage"
            padding-class="py-10"
            retry-label="Retry"
            :retrying="loading"
            @retry="emit('retry')"
        />

        <div
            v-else-if="alerts.length === 0"
            class="rounded-xl border border-dashed border-neutral-200 px-4 py-6 text-center text-[13px]/5 text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
        >
            {{
                openSnapshot !== null && !openSnapshot.configured
                    ? "Connect a GitHub App to inspect security alerts."
                    : "No matching security advisories in this scope."
            }}
        </div>

        <ul v-else class="space-y-2.5">
            <li
                v-for="alert in alerts"
                :key="alert.id"
                class="rounded-xl border border-neutral-200 bg-white p-3.5 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="flex items-center justify-between gap-2">
                    <div class="flex min-w-0 items-center gap-2">
                        <span
                            class="inline-flex shrink-0 items-center rounded-md border px-1.5 py-0.5 text-[11px]/3.5 font-medium"
                            :class="severityBadgeClass(alert.severity)"
                        >
                            {{ formatSecuritySeverity(alert.severity) }}
                        </span>
                        <span
                            v-if="isMultiRepoScope && alert.repo"
                            class="font-mono truncate text-[11.5px]/4 text-neutral-500 dark:text-neutral-400"
                        >
                            {{ formatRepoShortName(alert.repo) }}
                        </span>
                    </div>
                    <span
                        v-if="alert.created_at"
                        class="font-mono shrink-0 whitespace-nowrap text-[11.5px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ formatRelativeTime(alert.created_at, snapshotNowMs) }}
                    </span>
                </div>

                <div class="mt-2">
                    <a
                        v-if="alert.url"
                        :href="alert.url"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="text-[13px]/4.5 font-medium text-neutral-950 underline decoration-neutral-300 underline-offset-3 transition-colors hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:decoration-neutral-700 dark:hover:decoration-white dark:focus-visible:outline-white"
                    >
                        {{ alert.title }}
                    </a>
                    <span
                        v-else
                        class="text-[13px]/4.5 font-medium text-neutral-950 dark:text-white"
                    >
                        {{ alert.title }}
                    </span>
                </div>

                <div
                    v-if="alert.package_name || alert.installed_version || alert.fixed_version"
                    class="font-mono mt-2 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11.5px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    <span v-if="alert.package_name" class="text-neutral-700 dark:text-neutral-300">
                        {{ alert.package_name }}
                    </span>
                    <span v-if="alert.ecosystem">
                        ({{ formatPackageEcosystem(alert.ecosystem) }})
                    </span>
                    <template v-if="alert.installed_version">
                        <span aria-hidden="true">·</span>
                        <span class="whitespace-nowrap">{{ alert.installed_version }}</span>
                    </template>
                    <template v-if="alert.fixed_version">
                        <span aria-hidden="true">→</span>
                        <span
                            class="whitespace-nowrap font-medium text-emerald-700 dark:text-emerald-400"
                        >
                            {{ alert.fixed_version }}
                        </span>
                    </template>
                </div>

                <div
                    class="font-mono mt-1 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px]/4 text-neutral-500 dark:text-neutral-400"
                >
                    <span>{{ formatSecuritySource(alert.source) }}</span>
                    <template v-if="alert.advisory_ids.length > 0">
                        <span aria-hidden="true">·</span>
                        <span class="truncate">{{
                            alert.advisory_ids.slice(0, 2).join(", ")
                        }}</span>
                    </template>
                </div>
            </li>
        </ul>
    </div>
</template>
