<script setup lang="ts">
import { formatNumber } from "~~/shared/utils/format";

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

const tabElements = new Map<WorkspaceTab, HTMLButtonElement>();

function setTabRef(id: WorkspaceTab, el: unknown): void {
    if (el instanceof HTMLButtonElement) {
        tabElements.set(id, el);
    } else {
        tabElements.delete(id);
    }
}

function onTabKeyDown(event: KeyboardEvent, currentIndex: number): void {
    const tabs = workspaceTabs.value;
    if (tabs.length === 0) {
        return;
    }
    let nextIndex: number;
    if (event.key === "ArrowRight") {
        nextIndex = (currentIndex + 1) % tabs.length;
    } else if (event.key === "ArrowLeft") {
        nextIndex = (currentIndex - 1 + tabs.length) % tabs.length;
    } else if (event.key === "Home") {
        nextIndex = 0;
    } else if (event.key === "End") {
        nextIndex = tabs.length - 1;
    } else {
        return;
    }
    event.preventDefault();
    const target = tabs[nextIndex];
    if (target) {
        activeTab.value = target.id as WorkspaceTab;
        tabElements.get(target.id as WorkspaceTab)?.focus();
    }
}

const securityTabDotClass = computed(() => {
    if (!openSnapshot.value?.configured || securityCounts.value.total === 0) {
        return null;
    }
    if (securityCounts.value.critical > 0 || securityCounts.value.high > 0) {
        return "bg-rose-500";
    }
    return "bg-amber-500";
});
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
                select-class="w-34 bg-white dark:bg-neutral-950"
            />
        </template>

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            :description="errorMessage"
            class="mb-6"
        />

        <UAlert
            v-else-if="activeSnapshot && !activeSnapshot.configured"
            color="neutral"
            variant="outline"
            title="Source Control not configured."
            description="Configure a GitHub App via FORGES_GITHUB_APP_ID, FORGES_GITHUB_PRIVATE_KEY, and FORGES_GITHUB_INSTALLATION_ID to enable Source Control."
            class="mb-6 bg-white dark:bg-neutral-950"
        />

        <UAlert
            v-else-if="activeSnapshot?.error"
            color="warning"
            variant="subtle"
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
        <section
            class="mt-6 flex min-h-105 flex-col rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950"
        >
            <!-- Tab bar & active view filters -->
            <div
                class="flex flex-col justify-between gap-3 border-b border-neutral-200 px-5 pt-3 sm:flex-row sm:items-center dark:border-neutral-800"
            >
                <div
                    role="tablist"
                    aria-label="Source Control views"
                    class="-mb-px flex items-center gap-5 overflow-x-auto"
                >
                    <button
                        v-for="(tab, idx) in workspaceTabs"
                        :id="`sc-tab-${tab.id}`"
                        :key="tab.id"
                        :ref="(el) => setTabRef(tab.id, el)"
                        type="button"
                        role="tab"
                        :aria-selected="activeTab === tab.id"
                        :aria-controls="`sc-panel-${tab.id}`"
                        :tabindex="activeTab === tab.id ? 0 : -1"
                        class="inline-flex shrink-0 cursor-pointer items-center gap-1.5 border-b-2 pb-3 pt-1 text-[14px] font-medium transition-colors duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-900 dark:focus-visible:ring-white"
                        :class="
                            activeTab === tab.id
                                ? 'border-neutral-950 text-neutral-950 dark:border-white dark:text-white'
                                : 'border-transparent text-neutral-500 hover:text-neutral-900 dark:text-neutral-400 dark:hover:text-neutral-100'
                        "
                        @click="activeTab = tab.id"
                        @keydown="onTabKeyDown($event, idx)"
                    >
                        <span
                            v-if="tab.id === 'security' && securityTabDotClass"
                            class="h-1.5 w-1.5 shrink-0 rounded-full"
                            :class="securityTabDotClass"
                            aria-hidden="true"
                        />
                        <span>{{ tab.label }}</span>
                        <span
                            class="text-[13px] tabular-nums"
                            :class="
                                activeTab === tab.id
                                    ? 'text-neutral-600 dark:text-neutral-300'
                                    : 'text-neutral-500 dark:text-neutral-400'
                            "
                        >
                            {{ tab.count !== null ? formatNumber(tab.count) : "-" }}
                        </span>
                    </button>
                </div>

                <div class="flex min-h-8 shrink-0 flex-wrap items-center gap-2 pb-3 sm:pb-2.5">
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
                        class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        Latest workflow runs
                    </span>
                </div>
            </div>

            <!-- Workspace body -->
            <div
                :id="`sc-panel-${activeTab}`"
                role="tabpanel"
                :aria-labelledby="`sc-tab-${activeTab}`"
                class="flex-1 p-5"
            >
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
            </div>
        </section>
    </AdminPanel>
</template>
