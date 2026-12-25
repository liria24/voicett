<script setup lang="ts">
import type { InfraLogType, InfraWorkspaceTab } from "~~/shared/types/infra";
import { formatNumber } from "~~/shared/utils/format";

import type { AdminTabItem } from "~/components/AdminTabbedCard.vue";
import { INFRA_SCOPE_OPTIONS } from "~/composables/useInfraData";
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

const adminTabs = computed<AdminTabItem<InfraWorkspaceTab>[]>(() => [
    {
        id: "topology",
        label: "Topology",
        count: null,
    },
    {
        id: "logs",
        label: "Logs",
        count: snapshotLoaded.value ? formatNumber(totalVisibleCount.value) : null,
        dotClass: liveEnabled.value && streamMode.value === "sse" ? "bg-emerald-500" : undefined,
    },
    {
        id: "deployments",
        label: "Deployments",
        count: core.value || web.value ? formatNumber(unifiedDeployments.value.length) : null,
    },
]);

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
        :flush="true"
        @refresh="handleRefresh"
    >
        <template #controls>
            <ResponsiveSegmentedControl
                v-model="selectedScope"
                :options="INFRA_SCOPE_OPTIONS"
                label="Platform scope"
                breakpoint="sm"
                select-class="w-28"
            />
        </template>

        <div
            v-if="errorMessage || (core?.configured && core.error)"
            class="border-b border-neutral-200 px-4 py-3 sm:px-6 dark:border-neutral-800"
        >
            <UAlert
                v-if="errorMessage"
                color="error"
                variant="subtle"
                icon="i-ph-warning-circle"
                :description="errorMessage"
            />
            <UAlert
                v-else-if="core?.configured && core.error"
                color="warning"
                variant="subtle"
                icon="i-ph-warning"
                title="Partial Core infrastructure data."
                :description="core.error"
            />
        </div>

        <!-- Persistent Collapsible 1h Core Load Strip (flush, no nested card box) -->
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
            :flush="true"
            @update:open="setLoadStripOpen($event)"
        />

        <!-- Full-bleed Tabbed Workspace (no redundant nested card around Topology) -->
        <AdminTabbedCard
            v-model="activeTab"
            :tabs="adminTabs"
            label="Infrastructure views"
            id-prefix="infra"
            :flush="true"
            :body-class="activeTab === 'topology' ? 'p-0' : 'p-4 sm:p-6'"
            class="flex-1"
        >
            <template #controls>
                <SegmentedControl
                    v-if="activeTab === 'logs'"
                    :model-value="logType"
                    :options="LOG_TYPE_OPTIONS"
                    label="Log stream channel"
                    @update:model-value="selectLogType($event)"
                />
                <span
                    v-else-if="activeTab === 'topology'"
                    class="px-1 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    Read-only · Env values hidden
                </span>
                <span v-else class="px-1 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                    Core &amp; Web releases
                </span>
            </template>

            <AdminInfraTopologyView
                v-if="activeTab === 'topology'"
                :core="core"
                :web="web"
                :selected-scope="selectedScope"
                :pending="infraPending"
                :snapshot-now-ms="snapshotNowMs"
                @inspect-logs="handleInspectLogs"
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
        </AdminTabbedCard>
    </AdminPanel>
</template>
