<script setup lang="ts">
import type { ChartSeries, ChartVerticalMarker } from "~~/shared/types/dashboard";
import type {
    InfraHttpLogEntry,
    InfraHttpStatusClass,
    InfraLogEntry,
    InfraLogLevel,
    InfraLogStreamMode,
    InfraLogType,
    RailwayDeploymentDetail,
} from "~~/shared/types/infra";
import {
    formatBytes,
    formatDeploymentStatus,
    formatLogTimeMs,
    formatNumber,
    formatRelativeTime,
} from "~~/shared/utils/format";

import {
    HTTP_STATUS_OPTIONS,
    LOG_LEVEL_OPTIONS,
    LOG_TYPE_OPTIONS,
} from "~/composables/useInfraLogs";
import { httpStatusTextClass, logLevelLabel, logLevelTextClass } from "~/utils/infra-styles";

const INITIAL_RENDER_LIMIT = 300;
const BOTTOM_SNAP_THRESHOLD_PX = 48;

const props = defineProps<{
    coreConfigured: boolean;
    infraPending: boolean;
    deployments: readonly RailwayDeploymentDetail[];
    latestDeploymentId: string | null;
    selectedDeploymentId: string;
    logType: InfraLogType;
    levelFilter: "all" | InfraLogLevel;
    httpStatusFilter: InfraHttpStatusClass;
    searchQuery: string;
    serverFilter: string;
    entries: readonly InfraLogEntry[];
    httpEntries: readonly InfraHttpLogEntry[];
    truncated: boolean;
    loading: boolean;
    snapshotLoaded: boolean;
    errorMessage: string | null;
    streamNotice: string | null;
    liveEnabled: boolean;
    streamMode: InfraLogStreamMode;
    canLiveStream: boolean;
    timeZone: string;
    timeZoneLabel: string;
    snapshotNowMs?: number;
    showLoadStrip?: boolean;
    loadStripOpen?: boolean;
    loadLabels?: string[];
    loadSeries?: ChartSeries[];
    loadMarkers?: ChartVerticalMarker[];
    loadLoading?: boolean;
    loadSummary?: {
        latestCpu: number | null;
        latestMemMb: number | null;
        peakMemMb: number | null;
    } | null;
}>();

const emit = defineEmits<{
    "update:logType": [value: InfraLogType];
    "update:levelFilter": [value: "all" | InfraLogLevel];
    "update:httpStatusFilter": [value: InfraHttpStatusClass];
    "update:searchQuery": [value: string];
    "update:loadStripOpen": [value: boolean];
    selectDeployment: [deploymentId: string];
    applyServerFilter: [];
    clearServerFilter: [];
    toggleLive: [enabled: boolean];
    retryLive: [];
}>();

const viewportRef = ref<HTMLElement | null>(null);
const expandedIds = shallowRef<ReadonlySet<string>>(new Set());
const copiedId = ref<string | null>(null);
const showAllBuffered = ref(false);
const followTail = ref(true);

let copyResetTimer: ReturnType<typeof setTimeout> | null = null;

const deploymentOptions = computed(() =>
    props.deployments.map((dep, idx) => {
        const sha = dep.commit_hash ? dep.commit_hash.slice(0, 7) : dep.id.slice(0, 8);
        const status = formatDeploymentStatus(dep.status);
        const age = formatRelativeTime(dep.created_at, props.snapshotNowMs);
        const isLatest = props.latestDeploymentId ? dep.id === props.latestDeploymentId : idx === 0;
        const prefix = isLatest ? "Latest · " : "";
        return {
            value: dep.id,
            label: `${prefix}${sha} · ${status} · ${age}`,
        };
    }),
);

const totalCount = computed(() =>
    props.logType === "http" ? props.httpEntries.length : props.entries.length,
);

const hiddenEarlierCount = computed(() => {
    if (showAllBuffered.value || totalCount.value <= INITIAL_RENDER_LIMIT) {
        return 0;
    }
    return totalCount.value - INITIAL_RENDER_LIMIT;
});

const visibleEntries = computed<readonly InfraLogEntry[]>(() => {
    if (hiddenEarlierCount.value === 0) {
        return props.entries;
    }
    return props.entries.slice(hiddenEarlierCount.value);
});

const visibleHttpEntries = computed<readonly InfraHttpLogEntry[]>(() => {
    if (hiddenEarlierCount.value === 0) {
        return props.httpEntries;
    }
    return props.httpEntries.slice(hiddenEarlierCount.value);
});

function toggleExpanded(id: string): void {
    const next = new Set(expandedIds.value);
    if (next.has(id)) {
        next.delete(id);
    } else {
        next.add(id);
    }
    expandedIds.value = next;
}

async function copyEntryJson(id: string, payload: unknown): Promise<void> {
    if (typeof navigator === "undefined" || !navigator.clipboard) {
        return;
    }
    try {
        await navigator.clipboard.writeText(JSON.stringify(payload, null, 2));
        copiedId.value = id;
        if (copyResetTimer !== null) {
            clearTimeout(copyResetTimer);
        }
        copyResetTimer = setTimeout(() => {
            copyResetTimer = null;
            copiedId.value = null;
        }, 1600);
    } catch {
        // Ignore restricted clipboard environments.
    }
}

function handleScroll(): void {
    const el = viewportRef.value;
    if (!el) {
        return;
    }
    const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
    followTail.value = distanceFromBottom <= BOTTOM_SNAP_THRESHOLD_PX;
}

function scrollToBottom(): void {
    const el = viewportRef.value;
    if (!el) {
        return;
    }
    el.scrollTop = el.scrollHeight;
    followTail.value = true;
}

// Watch tail entry IDs rather than `.length` so auto-scroll keeps working once the
// 1,000-line ring buffer reaches capacity.
watch(
    [() => props.entries.at(-1)?.id, () => props.httpEntries.at(-1)?.id],
    () => {
        if (!followTail.value) {
            return;
        }
        scrollToBottom();
    },
    { flush: "post" },
);

watch([() => props.selectedDeploymentId, () => props.logType], () => {
    expandedIds.value = new Set();
    showAllBuffered.value = false;
    followTail.value = true;
});

onMounted(() => {
    if (followTail.value && totalCount.value > 0) {
        scrollToBottom();
    }
});

const hasActiveFilter = computed(() => {
    if (props.searchQuery.trim() || props.serverFilter.trim()) {
        return true;
    }
    if (props.logType === "runtime" && props.levelFilter !== "all") {
        return true;
    }
    if (props.logType === "http" && props.httpStatusFilter !== "all") {
        return true;
    }
    return false;
});

function clearAllFilters(): void {
    if (props.logType === "runtime" && props.levelFilter !== "all") {
        emit("update:levelFilter", "all");
    }
    if (props.logType === "http" && props.httpStatusFilter !== "all") {
        emit("update:httpStatusFilter", "all");
    }
    if (props.serverFilter.trim()) {
        emit("clearServerFilter");
    } else if (props.searchQuery.trim()) {
        emit("update:searchQuery", "");
    }
}

onBeforeUnmount(() => {
    if (copyResetTimer !== null) {
        clearTimeout(copyResetTimer);
        copyResetTimer = null;
    }
});

const liveButtonLabel = computed(() => {
    if (!props.liveEnabled) {
        return "Live";
    }
    if (props.streamMode === "connecting") {
        return "Connecting";
    }
    if (props.streamMode === "polling") {
        return "Live (poll)";
    }
    return "Live";
});

function formatDurationMs(ms: number | null): string {
    if (ms === null) {
        return "-";
    }
    if (ms >= 1000) {
        return `${(ms / 1000).toFixed(2)}s`;
    }
    return `${Math.round(ms)} ms`;
}
</script>

<template>
    <AdminEmptyState
        v-if="!coreConfigured"
        figure="plug"
        figure-label="Railway not configured"
        description="Configure Railway environment variables to inspect live and historical Core deployment logs."
        padding-class="py-12"
        class="flex-1"
    />

    <div v-else class="flex flex-1 flex-col">
        <!-- Consolidated Single-Row Log Toolbar (flush) -->
        <div
            class="flex flex-wrap items-center justify-between gap-2.5 border-b border-neutral-200 bg-white px-4 py-2.5 sm:px-6 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="flex min-w-0 flex-1 flex-wrap items-center gap-2">
                <SegmentedControl
                    :model-value="logType"
                    :options="LOG_TYPE_OPTIONS"
                    label="Log stream channel"
                    @update:model-value="emit('update:logType', $event)"
                />

                <USelect
                    v-if="deploymentOptions.length > 0"
                    :model-value="selectedDeploymentId"
                    :items="deploymentOptions"
                    value-key="value"
                    label-key="label"
                    color="neutral"
                    variant="outline"
                    size="sm"
                    aria-label="Select deployment"
                    class="font-id w-full text-[13px] sm:w-56"
                    @update:model-value="emit('selectDeployment', String($event))"
                />

                <ResponsiveSegmentedControl
                    v-if="logType === 'runtime'"
                    :model-value="levelFilter"
                    :options="LOG_LEVEL_OPTIONS"
                    label="Filter log level"
                    breakpoint="md"
                    select-class="w-28"
                    @update:model-value="emit('update:levelFilter', $event)"
                />

                <ResponsiveSegmentedControl
                    v-else-if="logType === 'http'"
                    :model-value="httpStatusFilter"
                    :options="HTTP_STATUS_OPTIONS"
                    label="Filter HTTP status"
                    breakpoint="md"
                    select-class="w-28"
                    @update:model-value="emit('update:httpStatusFilter', $event)"
                />

                <form
                    class="flex min-w-44 flex-1 items-center gap-1.5 sm:max-w-xs"
                    @submit.prevent="emit('applyServerFilter')"
                >
                    <UInput
                        :model-value="searchQuery"
                        size="sm"
                        color="neutral"
                        variant="outline"
                        icon="i-ph-magnifying-glass"
                        placeholder="Search or Enter to query..."
                        aria-label="Filter logs"
                        class="w-full"
                        @update:model-value="emit('update:searchQuery', String($event))"
                    />
                </form>
            </div>

            <div class="flex shrink-0 items-center gap-2">
                <UTooltip
                    :text="
                        canLiveStream
                            ? liveEnabled
                                ? 'Stop live log stream'
                                : 'Stream live logs via Railway WebSocket'
                            : 'Live streaming is only available for active or in-progress deployments'
                    "
                >
                    <UButton
                        color="neutral"
                        :variant="liveEnabled ? 'solid' : 'outline'"
                        size="sm"
                        :disabled="!canLiveStream"
                        :aria-pressed="liveEnabled"
                        @click="emit('toggleLive', !liveEnabled)"
                    >
                        <span
                            v-if="liveEnabled && streamMode === 'sse'"
                            class="relative inline-flex size-2 shrink-0"
                        >
                            <span
                                class="voicett-status-ping absolute inline-flex h-full w-full rounded-full bg-emerald-400"
                            />
                            <span class="relative inline-flex size-2 rounded-full bg-emerald-400" />
                        </span>
                        <span
                            v-else
                            class="size-1.5 shrink-0 rounded-full"
                            :class="
                                liveEnabled && streamMode === 'polling'
                                    ? 'bg-amber-400'
                                    : liveEnabled && streamMode === 'connecting'
                                      ? 'bg-neutral-400'
                                      : 'bg-neutral-300 dark:bg-neutral-600'
                            "
                        />
                        <span>{{ liveButtonLabel }}</span>
                    </UButton>
                </UTooltip>
            </div>
        </div>

        <!-- Contextual Collapsible 1h Core Load Bar (syncs with Live logs) -->
        <AdminInfraLoadChartStrip
            v-if="showLoadStrip"
            :open="Boolean(loadStripOpen)"
            :time-zone-label="timeZoneLabel"
            :labels="loadLabels ?? []"
            :series="loadSeries ?? []"
            :markers="loadMarkers ?? []"
            :loading="Boolean(loadLoading)"
            :live-synced="liveEnabled && (streamMode === 'sse' || streamMode === 'polling')"
            :summary="loadSummary ?? null"
            :flush="true"
            @update:open="emit('update:loadStripOpen', $event)"
        />

        <!-- Contextual status strip (polling fallback, active server filter, buffer cap) -->
        <div
            v-if="streamNotice || serverFilter || truncated"
            class="flex flex-wrap items-center justify-between gap-2 border-b border-neutral-100 bg-white px-4 py-2 text-[12px]/4 text-neutral-500 sm:px-6 dark:border-neutral-900 dark:bg-neutral-950 dark:text-neutral-400"
        >
            <div class="flex flex-wrap items-center gap-3">
                <span v-if="streamNotice" class="inline-flex items-center gap-2">
                    <span class="size-1.5 rounded-full bg-amber-500" />
                    <span>{{ streamNotice }}</span>
                    <button
                        v-if="streamMode === 'polling' && canLiveStream"
                        type="button"
                        class="cursor-pointer rounded font-medium text-neutral-950 underline decoration-neutral-300 underline-offset-3 transition-colors hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:decoration-neutral-700 dark:hover:decoration-white dark:focus-visible:outline-white"
                        @click="emit('retryLive')"
                    >
                        Retry live
                    </button>
                </span>

                <span v-if="serverFilter" class="inline-flex items-center gap-1.5">
                    <span>Railway filter:</span>
                    <span class="font-id text-neutral-900 dark:text-neutral-100">
                        {{ serverFilter }}
                    </span>
                    <button
                        type="button"
                        class="cursor-pointer rounded underline decoration-neutral-300 underline-offset-3 transition-colors hover:text-neutral-950 hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:decoration-neutral-700 dark:hover:text-white dark:hover:decoration-white dark:focus-visible:outline-white"
                        @click="emit('clearServerFilter')"
                    >
                        Clear
                    </button>
                </span>
            </div>

            <span v-if="truncated" class="whitespace-nowrap tabular-nums">
                Latest 1,000 lines retained
            </span>
        </div>

        <div
            v-if="errorMessage"
            class="border-b border-neutral-200 px-4 py-3 sm:px-6 dark:border-neutral-800"
        >
            <UAlert
                color="warning"
                variant="subtle"
                icon="i-ph-warning"
                :description="errorMessage"
            />
        </div>

        <!-- Loading state -->
        <div
            v-if="infraPending || (loading && !snapshotLoaded)"
            class="flex-1 space-y-2 px-4 py-4 sm:px-6"
            aria-hidden="true"
        >
            <USkeleton v-for="n in 8" :key="n" class="h-7 w-full rounded" />
        </div>

        <!-- Empty state -->
        <AdminEmptyState
            v-else-if="totalCount === 0"
            figure="terminal"
            figure-label="No log lines"
            :description="
                deployments.length === 0
                    ? 'No deployments found for this service.'
                    : hasActiveFilter
                      ? 'No log entries match the current filter.'
                      : `No ${logType} logs recorded for this deployment.`
            "
            padding-class="py-12"
            class="flex-1"
        >
            <template v-if="hasActiveFilter" #actions>
                <UButton
                    color="neutral"
                    variant="outline"
                    size="sm"
                    label="Clear filters"
                    @click="clearAllFilters"
                />
            </template>
        </AdminEmptyState>

        <!-- Full-Bleed Edge-to-Edge Log Viewport -->
        <template v-else>
            <div class="relative flex flex-1 flex-col bg-neutral-50/40 dark:bg-black/35">
                <div
                    ref="viewportRef"
                    tabindex="0"
                    role="region"
                    aria-label="Deployment log output"
                    class="min-h-96 flex-1 overflow-y-auto focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 lg:max-h-[calc(100svh-12.5rem)] dark:focus-visible:outline-white"
                    @scroll="handleScroll"
                >
                    <div
                        v-if="hiddenEarlierCount > 0"
                        class="border-b border-neutral-200 bg-white px-4 py-2 text-center sm:px-6 dark:border-neutral-800 dark:bg-neutral-950"
                    >
                        <button
                            type="button"
                            class="cursor-pointer rounded text-[13px]/5 font-medium text-neutral-600 underline decoration-neutral-300 underline-offset-3 transition-colors hover:text-neutral-950 hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:decoration-neutral-700 dark:hover:text-white dark:hover:decoration-white dark:focus-visible:outline-white"
                            @click="showAllBuffered = true"
                        >
                            Show earlier {{ formatNumber(hiddenEarlierCount) }} lines
                        </button>
                    </div>

                    <!-- HTTP logs table -->
                    <div v-if="logType === 'http'" class="overflow-x-auto">
                        <table class="font-id w-full text-left text-[13px]/5">
                            <thead
                                class="sticky top-0 z-10 border-b border-neutral-200 bg-neutral-50 text-neutral-500 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-400"
                            >
                                <tr>
                                    <th
                                        class="text-micro whitespace-nowrap py-2.5 ps-4 pe-3 sm:ps-6"
                                    >
                                        Time ({{ timeZoneLabel }})
                                    </th>
                                    <th class="text-micro whitespace-nowrap px-2 py-2.5">Status</th>
                                    <th class="text-micro whitespace-nowrap px-2 py-2.5">Method</th>
                                    <th class="text-micro px-2 py-2.5">Path</th>
                                    <th
                                        class="text-micro hidden whitespace-nowrap px-2 py-2.5 text-right sm:table-cell"
                                    >
                                        Duration
                                    </th>
                                    <th
                                        class="text-micro hidden whitespace-nowrap px-2 py-2.5 text-right md:table-cell"
                                    >
                                        Size
                                    </th>
                                    <th
                                        class="text-micro hidden whitespace-nowrap py-2.5 ps-2 pe-4 text-right sm:pe-6 lg:table-cell"
                                    >
                                        Edge
                                    </th>
                                </tr>
                            </thead>
                            <tbody
                                class="divide-y divide-neutral-200/70 bg-white dark:divide-neutral-800/70 dark:bg-neutral-950"
                            >
                                <template v-for="row in visibleHttpEntries" :key="row.id">
                                    <tr
                                        class="cursor-pointer transition-colors hover:bg-neutral-50 dark:hover:bg-neutral-900/60"
                                        style="contain: layout style"
                                        @click="toggleExpanded(row.id)"
                                    >
                                        <td
                                            class="whitespace-nowrap py-2 ps-4 pe-3 text-neutral-500 sm:ps-6 dark:text-neutral-400"
                                        >
                                            {{ formatLogTimeMs(row.timestamp, timeZone) }}
                                        </td>
                                        <td
                                            class="whitespace-nowrap px-2 py-2 font-semibold"
                                            :class="httpStatusTextClass(row.http_status)"
                                        >
                                            {{ row.http_status || "-" }}
                                        </td>
                                        <td
                                            class="whitespace-nowrap px-2 py-2 text-neutral-700 dark:text-neutral-300"
                                        >
                                            {{ row.method }}
                                        </td>
                                        <td class="max-w-xs px-2 py-2">
                                            <button
                                                type="button"
                                                :aria-expanded="expandedIds.has(row.id)"
                                                :title="row.path"
                                                class="block w-full max-w-xs cursor-pointer truncate rounded text-left text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-100 dark:focus-visible:outline-white"
                                                @click.stop="toggleExpanded(row.id)"
                                            >
                                                {{ row.path }}
                                            </button>
                                        </td>
                                        <td
                                            class="hidden whitespace-nowrap px-2 py-2 text-right text-neutral-600 sm:table-cell dark:text-neutral-300"
                                        >
                                            {{ formatDurationMs(row.total_duration_ms) }}
                                        </td>
                                        <td
                                            class="hidden whitespace-nowrap px-2 py-2 text-right text-neutral-500 md:table-cell dark:text-neutral-400"
                                        >
                                            {{
                                                row.tx_bytes !== null
                                                    ? formatBytes(row.tx_bytes)
                                                    : "-"
                                            }}
                                        </td>
                                        <td
                                            class="hidden whitespace-nowrap py-2 ps-2 pe-4 text-right text-neutral-500 sm:pe-6 lg:table-cell dark:text-neutral-400"
                                        >
                                            {{ row.edge_region ?? "-" }}
                                        </td>
                                    </tr>
                                    <tr
                                        v-if="expandedIds.has(row.id)"
                                        class="bg-neutral-50/90 dark:bg-neutral-900/50"
                                    >
                                        <td
                                            colspan="7"
                                            class="font-id px-4 py-3 text-[13px]/5 sm:px-6"
                                        >
                                            <div
                                                class="flex flex-wrap items-start justify-between gap-3"
                                            >
                                                <dl
                                                    class="grid grid-cols-1 gap-x-6 gap-y-1.5 sm:grid-cols-2"
                                                >
                                                    <div v-if="row.request_id">
                                                        <dt
                                                            class="inline text-neutral-500 dark:text-neutral-400"
                                                        >
                                                            request_id:
                                                        </dt>
                                                        <dd
                                                            class="ms-1.5 inline whitespace-nowrap text-neutral-900 dark:text-neutral-100"
                                                        >
                                                            {{ row.request_id }}
                                                        </dd>
                                                    </div>
                                                    <div v-if="row.host">
                                                        <dt
                                                            class="inline text-neutral-500 dark:text-neutral-400"
                                                        >
                                                            host:
                                                        </dt>
                                                        <dd
                                                            class="ms-1.5 inline text-neutral-900 dark:text-neutral-100"
                                                        >
                                                            {{ row.host }}
                                                        </dd>
                                                    </div>
                                                    <div v-if="row.upstream_duration_ms !== null">
                                                        <dt
                                                            class="inline text-neutral-500 dark:text-neutral-400"
                                                        >
                                                            upstream:
                                                        </dt>
                                                        <dd
                                                            class="ms-1.5 inline whitespace-nowrap text-neutral-900 dark:text-neutral-100"
                                                        >
                                                            {{
                                                                formatDurationMs(
                                                                    row.upstream_duration_ms,
                                                                )
                                                            }}
                                                        </dd>
                                                    </div>
                                                    <div v-if="row.src_ip">
                                                        <dt
                                                            class="inline text-neutral-500 dark:text-neutral-400"
                                                        >
                                                            src_ip:
                                                        </dt>
                                                        <dd
                                                            class="ms-1.5 inline whitespace-nowrap text-neutral-900 dark:text-neutral-100"
                                                        >
                                                            {{ row.src_ip }}
                                                        </dd>
                                                    </div>
                                                    <div v-if="row.client_ua" class="sm:col-span-2">
                                                        <dt
                                                            class="inline text-neutral-500 dark:text-neutral-400"
                                                        >
                                                            user_agent:
                                                        </dt>
                                                        <dd
                                                            class="ms-1.5 inline break-all text-neutral-900 dark:text-neutral-100"
                                                        >
                                                            {{ row.client_ua }}
                                                        </dd>
                                                    </div>
                                                    <div
                                                        v-if="row.upstream_errors"
                                                        class="sm:col-span-2"
                                                    >
                                                        <dt
                                                            class="inline text-rose-700 dark:text-rose-400"
                                                        >
                                                            upstream_errors:
                                                        </dt>
                                                        <dd
                                                            class="ms-1.5 inline break-all text-neutral-900 dark:text-neutral-100"
                                                        >
                                                            {{ row.upstream_errors }}
                                                        </dd>
                                                    </div>
                                                    <div
                                                        v-if="row.response_details"
                                                        class="sm:col-span-2"
                                                    >
                                                        <dt
                                                            class="inline text-neutral-500 dark:text-neutral-400"
                                                        >
                                                            details:
                                                        </dt>
                                                        <dd
                                                            class="ms-1.5 inline break-all text-neutral-900 dark:text-neutral-100"
                                                        >
                                                            {{ row.response_details }}
                                                        </dd>
                                                    </div>
                                                </dl>
                                                <UButton
                                                    size="xs"
                                                    color="neutral"
                                                    variant="outline"
                                                    :icon="
                                                        copiedId === row.id
                                                            ? 'i-ph-check'
                                                            : 'i-ph-copy'
                                                    "
                                                    :label="
                                                        copiedId === row.id ? 'Copied' : 'Copy JSON'
                                                    "
                                                    class="font-sans"
                                                    @click.stop="copyEntryJson(row.id, row)"
                                                />
                                            </div>
                                        </td>
                                    </tr>
                                </template>
                            </tbody>
                        </table>
                    </div>

                    <!-- Runtime & Build structured log rows -->
                    <div
                        v-else
                        class="divide-y divide-neutral-200/70 bg-white dark:divide-neutral-800/70 dark:bg-neutral-950"
                    >
                        <div
                            v-for="entry in visibleEntries"
                            :key="entry.id"
                            style="contain: layout style"
                        >
                            <button
                                type="button"
                                :aria-expanded="expandedIds.has(entry.id)"
                                class="font-id flex w-full cursor-pointer flex-col gap-0.5 px-4 py-2 text-left text-[13px]/5 transition-colors hover:bg-neutral-50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 sm:grid sm:grid-cols-[6.5rem_2.5rem_minmax(0,1fr)] sm:items-baseline sm:gap-2.5 sm:px-6 dark:hover:bg-neutral-900/60 dark:focus-visible:outline-white"
                                @click="toggleExpanded(entry.id)"
                            >
                                <span
                                    class="flex items-baseline gap-2 whitespace-nowrap sm:contents"
                                >
                                    <span
                                        class="whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                                    >
                                        {{ formatLogTimeMs(entry.timestamp, timeZone) }}
                                    </span>
                                    <span
                                        class="whitespace-nowrap font-semibold"
                                        :class="logLevelTextClass(entry.level)"
                                    >
                                        {{ logLevelLabel(entry.level) }}
                                    </span>
                                </span>
                                <span class="min-w-0 wrap-break-word">
                                    <span class="text-neutral-950 dark:text-neutral-100">
                                        {{ entry.message }}
                                    </span>
                                    <template v-if="entry.attributes.length > 0">
                                        <span
                                            v-for="attr in entry.attributes.slice(0, 3)"
                                            :key="attr.key"
                                            class="ms-2 text-neutral-500 dark:text-neutral-400"
                                        >
                                            {{ attr.key }}={{ attr.value }}
                                        </span>
                                        <span
                                            v-if="entry.attributes.length > 3"
                                            class="ms-2 text-neutral-500 dark:text-neutral-400"
                                        >
                                            +{{ entry.attributes.length - 3 }}
                                        </span>
                                    </template>
                                </span>
                            </button>

                            <div
                                v-if="expandedIds.has(entry.id)"
                                class="font-id border-t border-dashed border-neutral-200 bg-neutral-50/90 px-4 py-3 text-[13px]/5 sm:px-6 dark:border-neutral-800 dark:bg-neutral-900/50"
                            >
                                <div class="flex flex-wrap items-start justify-between gap-3">
                                    <dl class="min-w-0 flex-1 space-y-1">
                                        <div class="flex flex-wrap gap-x-2">
                                            <dt class="text-neutral-500 dark:text-neutral-400">
                                                timestamp:
                                            </dt>
                                            <dd class="text-neutral-900 dark:text-neutral-100">
                                                {{ entry.timestamp }}
                                            </dd>
                                        </div>
                                        <div
                                            v-for="attr in entry.attributes"
                                            :key="attr.key"
                                            class="flex flex-wrap gap-x-2"
                                        >
                                            <dt class="text-neutral-500 dark:text-neutral-400">
                                                {{ attr.key }}:
                                            </dt>
                                            <dd
                                                class="break-all text-neutral-900 dark:text-neutral-100"
                                            >
                                                {{ attr.value }}
                                            </dd>
                                        </div>
                                        <p
                                            v-if="entry.attributes.length === 0"
                                            class="text-neutral-500 dark:text-neutral-400"
                                        >
                                            No structured attributes on this line.
                                        </p>
                                    </dl>

                                    <UButton
                                        size="xs"
                                        color="neutral"
                                        variant="outline"
                                        :icon="copiedId === entry.id ? 'i-ph-check' : 'i-ph-copy'"
                                        :label="copiedId === entry.id ? 'Copied' : 'Copy JSON'"
                                        class="shrink-0 font-sans"
                                        @click.stop="copyEntryJson(entry.id, entry)"
                                    />
                                </div>
                            </div>
                        </div>
                    </div>
                </div>

                <!-- Jump to latest button when scrolled up -->
                <div
                    v-if="!followTail && totalCount > 0"
                    class="pointer-events-none absolute inset-x-0 bottom-3 flex justify-end px-4 sm:px-6"
                >
                    <UButton
                        size="xs"
                        color="neutral"
                        variant="solid"
                        icon="i-ph-arrow-down"
                        label="Jump to latest"
                        class="pointer-events-auto shadow-md"
                        @click="scrollToBottom"
                    />
                </div>
            </div>

            <!-- Slim Flush Footer -->
            <div
                class="flex flex-wrap items-center justify-between gap-2 border-t border-neutral-200 bg-white px-4 py-2 text-[12px]/4 text-neutral-500 sm:px-6 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-400"
            >
                <span class="tabular-nums">
                    {{ formatNumber(totalCount) }} {{ totalCount === 1 ? "line" : "lines" }} ·
                    {{ timeZoneLabel }} · click a row to inspect details
                </span>
                <span>Queries Railway API directly (Sleep-Safe)</span>
            </div>
        </template>
    </div>
</template>
