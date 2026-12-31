<script setup lang="ts">
import { formatNumber } from "~~/shared/utils/format";

import type { AdminTabItem } from "~/components/AdminTabbedCard.vue";
import {
    ECOSYSTEM_FILTER_OPTIONS,
    PACKAGE_VIEW_OPTIONS,
    SECURITY_FILTER_OPTIONS,
    THREAD_STATE_OPTIONS,
} from "~/composables/useSourceControlData";
import type { EcosystemFilter, WorkspaceTab } from "~/composables/useSourceControlData";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Source Control - voicett",
});

const {
    selectedRepo,
    activeTab,
    securityFocusTick,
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
    repoFilterOptions,
    isMultiRepoScope,
    scopedDependencyPrs,
    scopedCiRuns,
    filteredSecurityAlerts,
    allScannerStatuses,
    scopedOutdatedCounts,
    filteredDependencies,
    securityCounts,
    workspaceTabs,
    visibleThreads,
    prefetchThreadState,
    loadSnapshot,
    loadPackages,
    refreshAll,
} = await useSourceControlData();

const securityPaneRef = ref<HTMLElement | null>(null);

watch(
    securityFocusTick,
    (tick) => {
        if (tick > 0 && import.meta.client) {
            void nextTick(() => {
                securityPaneRef.value?.scrollIntoView({ behavior: "smooth", block: "start" });
            });
        }
    },
    { immediate: true },
);

const adminTabs = computed<AdminTabItem<WorkspaceTab>[]>(() =>
    workspaceTabs.value.map((tab) => ({
        id: tab.id,
        label: tab.label,
        count: tab.count !== null ? formatNumber(tab.count) : "—",
    })),
);

const ecosystemItems = computed(() =>
    ECOSYSTEM_FILTER_OPTIONS.map((opt) => ({
        label: opt.label,
        value: opt.value,
    })),
);

const securityAlertBadgeClass = computed(() => {
    if (!openSnapshot.value?.configured || securityCounts.value.total === 0) {
        return "bg-neutral-100 text-neutral-600 dark:bg-neutral-900 dark:text-neutral-400";
    }
    if (securityCounts.value.critical > 0 || securityCounts.value.high > 0) {
        return "bg-rose-500/12 text-rose-700 dark:bg-rose-500/20 dark:text-rose-300";
    }
    return "bg-amber-500/12 text-amber-800 dark:bg-amber-500/20 dark:text-amber-300";
});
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
                select-class="w-36"
            />
        </template>

        <AdminFlushBanner v-if="errorMessage" tone="error" :description="errorMessage" />

        <AdminFlushBanner
            v-else-if="activeSnapshot && !activeSnapshot.configured"
            tone="info"
            title="Source Control not configured."
            description="Configure a GitHub App via FORGES_GITHUB_APP_ID, FORGES_GITHUB_PRIVATE_KEY, and FORGES_GITHUB_INSTALLATION_ID to enable Source Control."
        />

        <AdminFlushBanner
            v-else-if="activeSnapshot?.error"
            tone="warning"
            title="Partial repository data."
            :description="activeSnapshot.error"
        />

        <!-- Wide 2-Pane Workspace: Main Tabs (Left) + Persistent Security Pane (Right / Stacked) -->
        <div
            class="grid flex-1 grid-cols-1 xl:grid-cols-[minmax(0,1fr)_minmax(21rem,25rem)] xl:divide-x xl:divide-neutral-200 dark:xl:divide-neutral-800"
        >
            <div class="flex min-w-0 flex-col">
                <AdminTabbedCard
                    v-model="activeTab"
                    :tabs="adminTabs"
                    label="Source Control views"
                    id-prefix="sc"
                    :flush="true"
                    body-class="p-5 sm:p-6"
                    min-height-class="min-h-0"
                >
                    <template #controls>
                        <InlineSwitch
                            v-if="activeTab === 'pull_requests' || activeTab === 'issues'"
                            :model-value="selectedThreadState"
                            :options="THREAD_STATE_OPTIONS"
                            label="Thread state"
                            @update:model-value="loadSnapshot($event)"
                            @mouseenter="
                                prefetchThreadState(
                                    selectedThreadState === 'open' ? 'closed' : 'open',
                                )
                            "
                        />
                        <div
                            v-else-if="activeTab === 'packages'"
                            class="flex flex-wrap items-center gap-3"
                        >
                            <InlineSwitch
                                v-model="selectedPackageView"
                                :options="PACKAGE_VIEW_OPTIONS"
                                label="Package view"
                            />
                            <USelect
                                v-if="selectedPackageView !== 'dep_prs'"
                                :model-value="selectedEcosystem"
                                :items="ecosystemItems"
                                value-key="value"
                                label-key="label"
                                color="neutral"
                                variant="outline"
                                size="xs"
                                aria-label="Package ecosystem"
                                class="w-36"
                                @update:model-value="
                                    selectedEcosystem = String($event) as EcosystemFilter
                                "
                            />
                        </div>
                        <span
                            v-else-if="activeTab === 'ci'"
                            class="font-mono px-1 text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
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
            </div>

            <!-- Persistent Right Security Pane -->
            <aside
                id="sc-security-pane"
                ref="securityPaneRef"
                aria-label="Repository security"
                class="border-t border-neutral-200 bg-neutral-50/40 p-5 sm:p-6 xl:border-t-0 dark:border-neutral-800 dark:bg-neutral-900/20"
            >
                <div class="xl:sticky xl:top-6">
                    <div
                        class="flex flex-wrap items-center justify-between gap-2 border-b border-neutral-200/80 pb-3 dark:border-neutral-800/80"
                    >
                        <div class="flex items-center gap-2">
                            <h2
                                class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                            >
                                Security
                            </h2>
                            <span
                                class="font-mono rounded-full px-1.5 py-0.5 text-[11px]/3.5 font-medium tabular-nums"
                                :class="securityAlertBadgeClass"
                            >
                                {{
                                    openSnapshot?.configured
                                        ? formatNumber(securityCounts.total)
                                        : "—"
                                }}
                            </span>
                        </div>

                        <InlineSwitch
                            v-model="selectedSecurityFilter"
                            :options="SECURITY_FILTER_OPTIONS"
                            label="Filter security severity"
                        />
                    </div>

                    <AdminSourceControlSecurityTab
                        :scanners="allScannerStatuses"
                        :alerts="filteredSecurityAlerts"
                        :open-snapshot="openSnapshot"
                        :pending="
                            (snapshotPending || packagesPending) &&
                            filteredSecurityAlerts.length === 0
                        "
                        :loading="isLoading"
                        :error-message="errorMessage"
                        :is-multi-repo-scope="isMultiRepoScope"
                        :snapshot-now-ms="snapshotNowMs"
                        @retry="refreshAll(true)"
                    />
                </div>
            </aside>
        </div>
    </AdminPanel>
</template>
