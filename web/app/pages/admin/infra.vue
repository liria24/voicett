<script setup lang="ts">
import type { InfraLogType, InfraWorkspaceTab } from "~~/shared/types/infra";
import { formatNumber } from "~~/shared/utils/format";

import { INFRA_SCOPE_OPTIONS } from "~/composables/useInfraData";
import type { InfraWorkspaceTabItem } from "~/composables/useInfraData";
import { LOG_TYPE_OPTIONS } from "~/composables/useInfraLogs";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Infrastructure - voicett",
});

const {
    selectedScope,
    activeTab,
    loadStripOpen,
    setLoadStripOpen,
    toggleScopeCard,
    timeZone,
    timeZoneLabel,
    errorMessage,
    loading,
    infraPending,
    chartPending1h,
    lastUpdated,
    snapshotNowMs,
    core,
    web,
    showLoadStrip,
    chartLabels1h,
    chartSeries1h,
    chartMarkers1h,
    loadSummary1h,
    unifiedDeployments,
    refreshAll,
    refreshMetrics1h,
} = useInfraData();

const coreDeployments = computed(() => core.value?.deployments ?? []);
const coreLatestDeployment = computed(() => core.value?.latest_deployment ?? null);
const isLogsTabActive = computed(() => activeTab.value === "logs");

const {
    selectedDeploymentId,
    logType,
    levelFilter,
    httpStatusFilter,
    searchQuery,
    serverFilter,
    filteredEntries,
    filteredHttpEntries,
    totalVisibleCount,
    truncated,
    snapshotLoaded,
    loading: logsLoading,
    errorMessage: logsError,
    streamNotice,
    liveEnabled,
    streamMode,
    canLiveStream,
    loadSnapshot,
    setLiveEnabled,
    retryLiveStream,
    applyServerFilter,
    selectDeployment,
    selectLogType,
} = useInfraLogs({
    deployments: coreDeployments,
    latestDeployment: coreLatestDeployment,
    isLogsTabActive,
    onLiveMetricsTick: () => {
        void refreshMetrics1h(false);
    },
});

const workspaceTabs = computed<InfraWorkspaceTabItem[]>(() => [
    {
        id: "resources",
        label: "Resources & config",
        count: null,
    },
    {
        id: "logs",
        label: "Logs",
        count: snapshotLoaded.value ? totalVisibleCount.value : null,
    },
    {
        id: "deployments",
        label: "Deployments",
        count: core.value || web.value ? unifiedDeployments.value.length : null,
    },
]);

const tabElements = new Map<InfraWorkspaceTab, HTMLButtonElement>();

function setTabRef(id: InfraWorkspaceTab, el: unknown): void {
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
        activeTab.value = target.id;
        tabElements.get(target.id)?.focus();
    }
}

function handleInspectLogs(deploymentId: string, nextType: InfraLogType): void {
    if (selectedScope.value === "web") {
        selectedScope.value = "all";
    }
    activeTab.value = "logs";
    selectDeployment(deploymentId, nextType);
}

function handleClearServerFilter(): void {
    searchQuery.value = "";
    applyServerFilter();
}

function handleRefresh(): void {
    void refreshAll();
    if (activeTab.value === "logs" && !liveEnabled.value) {
        void loadSnapshot();
    }
}
</script>

<template>
    <AdminPanel
        id="infra"
        title="Infrastructure"
        :loading="loading || logsLoading"
        :last-updated="lastUpdated"
        @refresh="handleRefresh"
    >
        <template #controls>
            <ResponsiveSegmentedControl
                v-model="selectedScope"
                :options="INFRA_SCOPE_OPTIONS"
                label="Platform scope"
                breakpoint="sm"
                select-class="w-28 bg-white dark:bg-neutral-950"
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
            v-else-if="core?.configured && core.error"
            color="warning"
            variant="subtle"
            title="Partial Core infrastructure data."
            :description="core.error"
            class="mb-6"
        />

        <AdminInfraPlatformHealthStrip
            :core="core"
            :web="web"
            :selected-scope="selectedScope"
            :pending="infraPending"
            :error-message="errorMessage"
            :snapshot-now-ms="snapshotNowMs"
            @select-platform="toggleScopeCard($event)"
        />

        <!-- Persistent Collapsible 1h Core Load Strip (stays mounted across tab switches) -->
        <AdminInfraLoadChartStrip
            v-if="showLoadStrip"
            :open="loadStripOpen"
            :time-zone-label="timeZoneLabel"
            :labels="chartLabels1h"
            :series="chartSeries1h"
            :markers="chartMarkers1h"
            :loading="chartPending1h"
            :live-synced="liveEnabled && (streamMode === 'sse' || streamMode === 'polling')"
            :summary="loadSummary1h"
            @update:open="setLoadStripOpen($event)"
        />

        <!-- Unified Tabbed Workspace -->
        <section
            class="mt-6 flex min-h-105 flex-col rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div
                class="flex flex-col justify-between gap-3 border-b border-neutral-200 px-5 pt-3 sm:flex-row sm:items-center dark:border-neutral-800"
            >
                <div
                    role="tablist"
                    aria-label="Infrastructure views"
                    class="-mb-px flex items-center gap-4 overflow-x-auto sm:gap-5"
                >
                    <button
                        v-for="(tab, idx) in workspaceTabs"
                        :id="`infra-tab-${tab.id}`"
                        :key="tab.id"
                        :ref="(el) => setTabRef(tab.id, el)"
                        type="button"
                        role="tab"
                        :aria-selected="activeTab === tab.id"
                        :aria-controls="`infra-panel-${tab.id}`"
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
                            v-if="tab.id === 'logs' && liveEnabled && streamMode === 'sse'"
                            class="h-1.5 w-1.5 shrink-0 rounded-full bg-emerald-500"
                            aria-hidden="true"
                        />
                        <span>{{ tab.label }}</span>
                        <span
                            v-if="tab.count !== null"
                            class="text-[13px] tabular-nums"
                            :class="
                                activeTab === tab.id
                                    ? 'text-neutral-600 dark:text-neutral-300'
                                    : 'text-neutral-500 dark:text-neutral-400'
                            "
                        >
                            {{ formatNumber(tab.count) }}
                        </span>
                    </button>
                </div>

                <div class="flex min-h-8 shrink-0 flex-wrap items-center gap-2 pb-3 sm:pb-2.5">
                    <SegmentedControl
                        v-if="activeTab === 'logs'"
                        :model-value="logType"
                        :options="LOG_TYPE_OPTIONS"
                        label="Log stream channel"
                        @update:model-value="selectLogType($event)"
                    />
                    <span
                        v-else-if="activeTab === 'resources'"
                        class="text-[13px] text-neutral-500 dark:text-neutral-400"
                    >
                        Read-only · Env values hidden
                    </span>
                    <span v-else class="text-[13px] text-neutral-500 dark:text-neutral-400">
                        Core &amp; Web releases
                    </span>
                </div>
            </div>

            <div
                :id="`infra-panel-${activeTab}`"
                role="tabpanel"
                :aria-labelledby="`infra-tab-${activeTab}`"
                class="flex-1 p-5"
            >
                <AdminInfraResourcesConfigTab
                    v-if="activeTab === 'resources'"
                    :core="core"
                    :web="web"
                    :selected-scope="selectedScope"
                    :pending="infraPending"
                />

                <AdminInfraLogsTab
                    v-else-if="activeTab === 'logs'"
                    :scope="selectedScope"
                    :core-configured="core === null || core.configured"
                    :infra-pending="infraPending"
                    :deployments="coreDeployments"
                    :latest-deployment-id="coreLatestDeployment?.id ?? null"
                    :selected-deployment-id="selectedDeploymentId"
                    :log-type="logType"
                    :level-filter="levelFilter"
                    :http-status-filter="httpStatusFilter"
                    :search-query="searchQuery"
                    :server-filter="serverFilter"
                    :entries="filteredEntries"
                    :http-entries="filteredHttpEntries"
                    :truncated="truncated"
                    :loading="logsLoading"
                    :snapshot-loaded="snapshotLoaded"
                    :error-message="logsError"
                    :stream-notice="streamNotice"
                    :live-enabled="liveEnabled"
                    :stream-mode="streamMode"
                    :can-live-stream="canLiveStream"
                    :time-zone="timeZone"
                    :time-zone-label="timeZoneLabel"
                    :snapshot-now-ms="snapshotNowMs"
                    @update:level-filter="levelFilter = $event"
                    @update:http-status-filter="httpStatusFilter = $event"
                    @update:search-query="searchQuery = $event"
                    @select-deployment="selectDeployment($event)"
                    @apply-server-filter="applyServerFilter"
                    @clear-server-filter="handleClearServerFilter"
                    @toggle-live="setLiveEnabled($event)"
                    @retry-live="retryLiveStream"
                    @reload="loadSnapshot()"
                    @switch-to-core="selectedScope = 'core'"
                />

                <AdminInfraDeploymentsTab
                    v-else
                    :deployments="unifiedDeployments"
                    :pending="infraPending"
                    :time-zone="timeZone"
                    :snapshot-now-ms="snapshotNowMs"
                    @inspect-logs="handleInspectLogs"
                />
            </div>
        </section>
    </AdminPanel>
</template>
