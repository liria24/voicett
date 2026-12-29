<script setup lang="ts">
import { formatNumber } from "~~/shared/utils/format";

import type { AdminTabItem } from "~/components/AdminTabbedCard.vue";
import {
    ECOSYSTEM_FILTER_OPTIONS,
    PACKAGE_VIEW_OPTIONS,
    SECURITY_FILTER_OPTIONS,
    THREAD_STATE_OPTIONS,
} from "~/composables/useSourceControlData";
import type { WorkspaceTab } from "~/composables/useSourceControlData";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Source Control - voicett",
});

const {
    selectedRepo,
    activeTab,
    selectedThreadState,
    selectedSecurityFilter,
    selectedPackageView,
    selectedEcosystem,
    errorMessage,
    packagesError,
    activeSnapshot,
    openSnapshot,
    packagesSnapshot,
    isLoading,
    snapshotLoading,
    packagesLoading,
    snapshotPending,
    packagesPending,
    lastUpdated,
    snapshotNowMs,
    repoSummaries,
    repoFilterOptions,
    isMultiRepoScope,
    scopedDependencyPrs,
    scopedCiRuns,
    filteredSecurityAlerts,
    allScannerStatuses,
    scopedOutdatedCounts,
    filteredDependencies,
    alertCountByRepo,
    outdatedCountByRepo,
    securityCounts,
    workspaceTabs,
    visibleThreads,
    toggleRepoSelection,
    prefetchThreadState,
    loadSnapshot,
    loadPackages,
    refreshAll,
} = await useSourceControlData();

const securityTabDotClass = computed(() => {
    if (!openSnapshot.value?.configured || securityCounts.value.total === 0) {
        return undefined;
    }
    if (securityCounts.value.critical > 0 || securityCounts.value.high > 0) {
        return "bg-rose-500";
    }
    return "bg-amber-500";
});

const adminTabs = computed<AdminTabItem<WorkspaceTab>[]>(() =>
    workspaceTabs.value.map((tab) => ({
        id: tab.id,
        label: tab.label,
        count: tab.count !== null ? formatNumber(tab.count) : "-",
        dotClass: tab.id === "security" ? securityTabDotClass.value : undefined,
    })),
);
</script>

<template>
    <AdminPanel
        id="source-control"
        title="Source Control"
        :loading="isLoading"
        :last-updated="lastUpdated"
        :flush="true"
        @refresh="refreshAll(true)"
    >
        <template #controls>
            <ResponsiveSegmentedControl
                v-model="selectedRepo"
                :options="repoFilterOptions"
                label="Repository scope"
                breakpoint="md"
                select-class="w-34"
            />
        </template>

        <div
            v-if="errorMessage"
            role="alert"
            class="flex items-start gap-3 border-b border-neutral-200 bg-neutral-50/70 px-4 py-3 text-[13px]/5 text-neutral-900 sm:px-6 dark:border-neutral-800 dark:bg-neutral-900/50 dark:text-neutral-100"
        >
            <UIcon
                name="i-ph-warning-circle"
                class="mt-0.5 size-4 shrink-0 text-rose-600 dark:text-rose-400"
            />
            <span class="min-w-0 flex-1">{{ errorMessage }}</span>
        </div>

        <div
            v-else-if="activeSnapshot && !activeSnapshot.configured"
            role="status"
            class="flex items-start gap-3 border-b border-neutral-200 bg-neutral-50/70 px-4 py-3 text-[13px]/5 text-neutral-900 sm:px-6 dark:border-neutral-800 dark:bg-neutral-900/50 dark:text-neutral-100"
        >
            <UIcon
                name="i-ph-info"
                class="mt-0.5 size-4 shrink-0 text-neutral-500 dark:text-neutral-400"
            />
            <div class="min-w-0 flex-1">
                <p class="font-medium text-neutral-950 dark:text-white">
                    Source Control not configured.
                </p>
                <p class="text-[12px]/4 text-neutral-600 dark:text-neutral-400">
                    Configure a GitHub App via FORGES_GITHUB_APP_ID, FORGES_GITHUB_PRIVATE_KEY, and
                    FORGES_GITHUB_INSTALLATION_ID to enable Source Control.
                </p>
            </div>
        </div>

        <div
            v-else-if="activeSnapshot?.error"
            role="status"
            class="flex items-start gap-3 border-b border-neutral-200 bg-neutral-50/70 px-4 py-3 text-[13px]/5 text-neutral-900 sm:px-6 dark:border-neutral-800 dark:bg-neutral-900/50 dark:text-neutral-100"
        >
            <UIcon
                name="i-ph-warning"
                class="mt-0.5 size-4 shrink-0 text-amber-600 dark:text-amber-400"
            />
            <div class="min-w-0 flex-1">
                <p class="font-medium text-neutral-950 dark:text-white">Partial repository data.</p>
                <p class="text-[12px]/4 text-neutral-600 dark:text-neutral-400">
                    {{ activeSnapshot.error }}
                </p>
            </div>
        </div>

        <AdminSourceControlRepoHealthStrip
            :repos="repoSummaries"
            :selected-repo="selectedRepo"
            :open-snapshot="openSnapshot"
            :snapshot-pending="snapshotPending"
            :error-message="errorMessage"
            :alert-count-by-repo="alertCountByRepo"
            :outdated-count-by-repo="outdatedCountByRepo"
            :flush="true"
            @select-repo="toggleRepoSelection($event)"
        />

        <!-- Unified Tabbed Workspace -->
        <AdminTabbedCard
            v-model="activeTab"
            :tabs="adminTabs"
            label="Source Control views"
            id-prefix="sc"
            :flush="true"
            body-class="p-4 sm:p-6"
            min-height-class="min-h-0"
        >
            <template #controls>
                <SegmentedControl
                    v-if="activeTab === 'pull_requests' || activeTab === 'issues'"
                    :model-value="selectedThreadState"
                    :options="THREAD_STATE_OPTIONS"
                    label="Thread state"
                    @update:model-value="loadSnapshot($event)"
                    @hover="prefetchThreadState($event)"
                />
                <SegmentedControl
                    v-else-if="activeTab === 'security'"
                    v-model="selectedSecurityFilter"
                    :options="SECURITY_FILTER_OPTIONS"
                    label="Filter security severity"
                />
                <template v-else-if="activeTab === 'packages'">
                    <SegmentedControl
                        v-model="selectedPackageView"
                        :options="PACKAGE_VIEW_OPTIONS"
                        label="Package view"
                    />
                    <SegmentedControl
                        v-if="selectedPackageView !== 'dep_prs'"
                        v-model="selectedEcosystem"
                        :options="ECOSYSTEM_FILTER_OPTIONS"
                        label="Package ecosystem"
                    />
                </template>
                <span
                    v-else-if="activeTab === 'ci'"
                    class="px-1 text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                >
                    Latest workflow runs
                </span>
            </template>

            <AdminSourceControlThreadsTab
                v-if="activeTab === 'pull_requests' || activeTab === 'issues'"
                :kind="activeTab"
                :thread-state="selectedThreadState"
                :active-snapshot="activeSnapshot"
                :threads="visibleThreads"
                :pending="snapshotPending"
                :loading="snapshotLoading"
                :error-message="errorMessage"
                :is-multi-repo-scope="isMultiRepoScope"
                :snapshot-now-ms="snapshotNowMs"
                @retry="loadSnapshot(selectedThreadState, true)"
            />

            <AdminSourceControlSecurityTab
                v-else-if="activeTab === 'security'"
                :scanners="allScannerStatuses"
                :alerts="filteredSecurityAlerts"
                :open-snapshot="openSnapshot"
                :pending="
                    (snapshotPending || packagesPending) && filteredSecurityAlerts.length === 0
                "
                :loading="isLoading"
                :error-message="errorMessage"
                :is-multi-repo-scope="isMultiRepoScope"
                :snapshot-now-ms="snapshotNowMs"
                @retry="refreshAll(true)"
            />

            <AdminSourceControlPackagesTab
                v-else-if="activeTab === 'packages'"
                :package-view="selectedPackageView"
                :open-snapshot="openSnapshot"
                :packages-snapshot="packagesSnapshot"
                :outdated-counts="scopedOutdatedCounts"
                :dependency-prs="scopedDependencyPrs"
                :dependencies="filteredDependencies"
                :snapshot-pending="snapshotPending"
                :packages-pending="packagesPending"
                :snapshot-loading="snapshotLoading"
                :packages-loading="packagesLoading"
                :error-message="errorMessage"
                :packages-error="packagesError"
                :is-multi-repo-scope="isMultiRepoScope"
                :snapshot-now-ms="snapshotNowMs"
                @retry-snapshot="loadSnapshot('open', true)"
                @retry-packages="loadPackages(true)"
            />

            <AdminSourceControlCiRunsTab
                v-else-if="activeTab === 'ci'"
                :open-snapshot="openSnapshot"
                :ci-runs="scopedCiRuns"
                :pending="snapshotPending"
                :loading="snapshotLoading"
                :error-message="errorMessage"
                :is-multi-repo-scope="isMultiRepoScope"
                :snapshot-now-ms="snapshotNowMs"
                @retry="loadSnapshot('open', true)"
            />
        </AdminTabbedCard>
    </AdminPanel>
</template>
