<script setup lang="ts">
import type { SegmentedOption } from "~~/shared/types/dashboard";
import type { InfraLogType, InfraWorkspaceTab } from "~~/shared/types/infra";
import { formatNumber } from "~~/shared/utils/format";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Infrastructure - voicett",
});

const {
    deploymentsFilter,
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
    totalDeploymentsCount,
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

const viewOptions = computed<readonly SegmentedOption<InfraWorkspaceTab>[]>(() => [
    {
        value: "topology",
        label: "Topology",
    },
    {
        value: "logs",
        label: "Logs",
        dotClass: liveEnabled.value && streamMode.value === "sse" ? "bg-emerald-500" : undefined,
    },
    {
        value: "deployments",
        label: "Deployments",
        count: core.value || web.value ? formatNumber(totalDeploymentsCount.value) : null,
    },
]);

function handleInspectLogs(deploymentId: string, nextType: InfraLogType): void {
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
                v-model="activeTab"
                :options="viewOptions"
                label="Infrastructure views"
                breakpoint="sm"
                select-class="w-36"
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

        <AdminInfraTopologyView
            v-if="activeTab === 'topology'"
            :core="core"
            :web="web"
            :pending="infraPending"
            :snapshot-now-ms="snapshotNowMs"
            :time-zone-label="timeZoneLabel"
            :core-load-labels="chartLabels1h"
            :core-load-series="chartSeries1h"
            :core-load-markers="chartMarkers1h"
            :core-load-loading="chartPending1h"
            :core-load-summary="loadSummary1h"
            @inspect-logs="handleInspectLogs"
        />

        <AdminInfraLogsTab
            v-else-if="activeTab === 'logs'"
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
            :show-load-strip="showLoadStrip"
            :load-strip-open="loadStripOpen"
            :load-labels="chartLabels1h"
            :load-series="chartSeries1h"
            :load-markers="chartMarkers1h"
            :load-loading="chartPending1h"
            :load-summary="loadSummary1h"
            @update:log-type="selectLogType($event)"
            @update:level-filter="levelFilter = $event"
            @update:http-status-filter="httpStatusFilter = $event"
            @update:search-query="searchQuery = $event"
            @update:load-strip-open="setLoadStripOpen($event)"
            @select-deployment="selectDeployment($event)"
            @apply-server-filter="applyServerFilter"
            @clear-server-filter="handleClearServerFilter"
            @toggle-live="setLiveEnabled($event)"
            @retry-live="retryLiveStream"
        />

        <AdminInfraDeploymentsTab
            v-else
            :deployments="unifiedDeployments"
            :total-count="totalDeploymentsCount"
            :filter="deploymentsFilter"
            :pending="infraPending"
            :time-zone="timeZone"
            :snapshot-now-ms="snapshotNowMs"
            @update:filter="deploymentsFilter = $event"
            @inspect-logs="handleInspectLogs"
        />
    </AdminPanel>
</template>
