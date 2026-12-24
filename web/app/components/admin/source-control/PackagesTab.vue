<script setup lang="ts">
import type {
    PackageDependencyItem,
    SourceControlPackagesSnapshot,
    SourceControlSnapshot,
    SourceControlThreadItem,
} from "~~/shared/types/source-control";
import {
    formatPackageEcosystem,
    formatPackageUpdateKind,
    formatRelativeTime,
    formatRepoShortName,
} from "~~/shared/utils/format";

import type { PackageViewFilter } from "~/composables/useSourceControlData";
import { checkDotClass, checkStateLabel, updateTextClass } from "~/utils/source-control-styles";

const props = defineProps<{
    packageView: PackageViewFilter;
    openSnapshot: SourceControlSnapshot | null;
    packagesSnapshot: SourceControlPackagesSnapshot | null;
    outdatedCounts?: {
        total: number;
        outdated: number;
        major: number;
        minor: number;
        patch: number;
    };
    dependencyPrs: SourceControlThreadItem[];
    dependencies: PackageDependencyItem[];
    snapshotPending: boolean;
    packagesPending: boolean;
    snapshotLoading: boolean;
    packagesLoading: boolean;
    errorMessage: string | null;
    packagesError: string | null;
    isMultiRepoScope: boolean;
    snapshotNowMs?: number;
}>();

const outdatedBreakdownSummary = computed(() => {
    const s = props.outdatedCounts;
    if (!s || s.outdated <= 0) {
        return "";
    }
    const parts: string[] = [];
    if (s.major > 0) {
        parts.push(`${s.major} major`);
    }
    if (s.minor > 0) {
        parts.push(`${s.minor} minor`);
    }
    if (s.patch > 0) {
        parts.push(`${s.patch} patch`);
    }
    return parts.join(" · ");
});

const emit = defineEmits<{
    retrySnapshot: [];
    retryPackages: [];
}>();
</script>

<template>
    <template v-if="packageView === 'dep_prs'">
        <div v-if="snapshotPending" class="space-y-3" aria-hidden="true">
            <USkeleton v-for="n in 4" :key="n" class="h-12 w-full rounded-lg" />
        </div>

        <AdminEmptyState
            v-else-if="errorMessage && !openSnapshot"
            :description="errorMessage"
            padding-class="py-14"
            retry-label="Retry"
            :retrying="snapshotLoading"
            @retry="emit('retrySnapshot')"
        />

        <AdminEmptyState
            v-else-if="
                (openSnapshot !== null && !openSnapshot.configured) || dependencyPrs.length === 0
            "
            figure="rebuild"
            figure-label="No dependency pull requests"
            :description="
                openSnapshot !== null && !openSnapshot.configured
                    ? 'Connect a GitHub App to inspect dependency pull requests.'
                    : 'No open dependency update pull requests.'
            "
            padding-class="py-12"
        />

        <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
            <li
                v-for="pr in dependencyPrs"
                :key="`${pr.repo}:${pr.number}`"
                class="flex items-center justify-between gap-4 py-3 first:pt-0.5 last:pb-0.5"
            >
                <div class="min-w-0">
                    <a
                        v-if="pr.url"
                        :href="pr.url"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="block truncate text-[14px] font-medium text-neutral-950 transition-colors duration-150 hover:underline dark:text-white"
                    >
                        {{ pr.title }}
                    </a>
                    <p
                        class="mt-0.5 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        <span class="font-mono text-neutral-700 dark:text-neutral-300">
                            {{
                                isMultiRepoScope
                                    ? `${formatRepoShortName(pr.repo)}#${pr.number}`
                                    : `#${pr.number}`
                            }}
                        </span>
                        · {{ pr.author?.login ?? "bot" }} ·
                        {{ formatRelativeTime(pr.updated_at ?? pr.created_at, snapshotNowMs) }}
                    </p>
                </div>
                <span
                    v-if="pr.checks"
                    class="inline-flex shrink-0 items-center gap-1.5 text-[13px] text-neutral-600 dark:text-neutral-300"
                >
                    <span
                        class="h-1.5 w-1.5 rounded-full"
                        :class="checkDotClass(pr.checks.state)"
                    />
                    {{ checkStateLabel(pr.checks.state) }}
                </span>
            </li>
        </ul>
    </template>

    <template v-else>
        <UAlert
            v-if="packagesError && packagesSnapshot"
            color="warning"
            variant="subtle"
            :description="packagesError"
            class="mb-4"
        >
            <template #actions>
                <UButton
                    color="neutral"
                    variant="outline"
                    size="xs"
                    icon="i-ph-arrows-clockwise"
                    label="Retry"
                    :loading="packagesLoading"
                    @click="emit('retryPackages')"
                />
            </template>
        </UAlert>

        <div v-if="packagesPending" class="space-y-3" aria-hidden="true">
            <USkeleton v-for="n in 6" :key="n" class="h-10 w-full rounded" />
        </div>

        <AdminEmptyState
            v-else-if="packagesError && !packagesSnapshot"
            :description="packagesError"
            padding-class="py-14"
            retry-label="Retry"
            :retrying="packagesLoading"
            @retry="emit('retryPackages')"
        />

        <AdminEmptyState
            v-else-if="
                (packagesSnapshot !== null && !packagesSnapshot.configured) ||
                dependencies.length === 0
            "
            figure="rebuild"
            figure-label="Dependencies up to date"
            :description="
                packagesSnapshot !== null && !packagesSnapshot.configured
                    ? 'Connect a GitHub App to inspect package manifests.'
                    : packageView === 'outdated'
                      ? 'All checked direct dependencies are up to date.'
                      : 'No dependencies found in this scope.'
            "
            padding-class="py-12"
        />

        <div v-else class="overflow-x-auto">
            <p
                v-if="outdatedBreakdownSummary"
                class="mb-3 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
            >
                {{ outdatedBreakdownSummary }}
            </p>
            <table class="w-full text-left text-[14px]">
                <thead>
                    <tr
                        class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                    >
                        <th class="pb-2.5 pr-4 font-medium">Package</th>
                        <th class="hidden pb-2.5 pr-4 font-medium sm:table-cell">Source</th>
                        <th class="pb-2.5 pr-4 text-right font-medium">Current</th>
                        <th class="pb-2.5 pr-4 text-right font-medium">Latest</th>
                        <th class="pb-2.5 text-right font-medium">Status</th>
                    </tr>
                </thead>
                <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                    <tr
                        v-for="dep in dependencies"
                        :key="`${dep.repo}:${dep.manifest}:${dep.name}`"
                    >
                        <td class="py-2.5 pr-4">
                            <a
                                :href="dep.registry_url"
                                target="_blank"
                                rel="noopener noreferrer"
                                class="font-mono text-[13px] font-medium text-neutral-950 transition-colors duration-150 hover:underline dark:text-white"
                            >
                                {{ dep.name }}
                            </a>
                            <p
                                class="mt-0.5 text-[13px] text-neutral-500 sm:hidden dark:text-neutral-400"
                            >
                                {{
                                    isMultiRepoScope
                                        ? `${formatRepoShortName(dep.repo)} · ${dep.manifest}`
                                        : dep.manifest
                                }}
                            </p>
                        </td>
                        <td
                            class="hidden whitespace-nowrap py-2.5 pr-4 text-[13px] text-neutral-500 sm:table-cell dark:text-neutral-400"
                        >
                            <span
                                v-if="isMultiRepoScope"
                                class="text-neutral-700 dark:text-neutral-300"
                            >
                                {{ formatRepoShortName(dep.repo) }}
                            </span>
                            <span v-if="isMultiRepoScope" aria-hidden="true"> · </span>
                            <span>{{ dep.manifest }}</span>
                            <span aria-hidden="true"> · </span>
                            <span>{{ formatPackageEcosystem(dep.ecosystem) }}</span>
                        </td>
                        <td
                            class="whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[13px] tabular-nums text-neutral-600 dark:text-neutral-300"
                        >
                            {{ dep.current_spec }}
                        </td>
                        <td
                            class="whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[13px] tabular-nums text-neutral-950 dark:text-white"
                        >
                            {{ dep.latest_version ?? "-" }}
                        </td>
                        <td
                            class="whitespace-nowrap py-2.5 text-right text-[13px]"
                            :class="updateTextClass(dep.update_kind)"
                        >
                            {{ formatPackageUpdateKind(dep.update_kind) }}
                        </td>
                    </tr>
                </tbody>
            </table>
        </div>

        <p
            v-if="packagesSnapshot?.available"
            class="mt-4 border-t border-neutral-100 pt-3 text-[13px] text-neutral-500 dark:border-neutral-900 dark:text-neutral-400"
        >
            Checked {{ packagesSnapshot.manifests_read.join(", ") }}
            <template v-if="packagesSnapshot.truncated_lookups">
                · Registry lookups capped to stay within Worker subrequest budget
            </template>
        </p>
    </template>
</template>
