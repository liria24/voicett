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

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            icon="i-ph-warning-circle"
            :description="errorMessage"
            class="mb-6"
        />

        <UAlert
            v-else-if="activeSnapshot && !activeSnapshot.configured"
            color="neutral"
            variant="outline"
            icon="i-ph-info"
            title="Source Control not configured."
            description="Configure a GitHub App via FORGES_GITHUB_APP_ID, FORGES_GITHUB_PRIVATE_KEY, and FORGES_GITHUB_INSTALLATION_ID to enable Source Control."
            class="mb-6"
        />

        <UAlert
            v-else-if="activeSnapshot?.error"
            color="warning"
            variant="subtle"
            icon="i-ph-warning"
            title="Partial repository data."
            :description="activeSnapshot.error"
            class="mb-6"
        />

        <AdminSourceControlRepoHealthStrip
            :repos="repoSummaries"
            :selected-repo="selectedRepo"
            :open-snapshot="openSnapshot"
            :snapshot-pending="snapshotPending"
            :error-message="errorMessage"
            :alert-count-by-repo="alertCountByRepo"
            :outdated-count-by-repo="outdatedCountByRepo"
            @select-repo="toggleRepoSelection($event)"
        />

        <!-- Unified Tabbed Workspace -->
        <AdminTabbedCard
            v-model="activeTab"
            :tabs="adminTabs"
            label="Source Control views"
            id-prefix="sc"
            min-height-class="min-h-105"
            class="mt-6"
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
