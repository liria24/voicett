<script setup lang="ts">
import type { ChartSeries, ChartVerticalMarker } from "~~/shared/types/dashboard";
import type {
    CloudflareInfraSnapshot,
    InfraLogType,
    RailwayInfraSnapshot,
} from "~~/shared/types/infra";
import { formatNumber } from "~~/shared/utils/format";

import { adminClientCache } from "~/utils/admin-cache";
import { buildInfraTopologyGraph } from "~/utils/infra-topology-graph";
import type { TopologyEdge, TopologyNodeId } from "~/utils/infra-topology-graph";
import {
    createInfraTopologyController,
    InfraTopology,
    InfraTopologyFrame,
    InfraTopologyNode,
    InfraTopologyWorld,
} from "~/utils/infra-topology-primitive";

const props = defineProps<{
    core: RailwayInfraSnapshot | null;
    web: CloudflareInfraSnapshot | null;
    pending: boolean;
    snapshotNowMs?: number;
    timeZoneLabel?: string;
    coreLoadLabels?: string[];
    coreLoadSeries?: ChartSeries[];
    coreLoadMarkers?: ChartVerticalMarker[];
    coreLoadLoading?: boolean;
    coreLoadSummary?: {
        latestCpu: number | null;
        latestMemMb: number | null;
        peakMemMb: number | null;
    } | null;
}>();

const emit = defineEmits<{
    inspectLogs: [deploymentId: string, logType: InfraLogType];
}>();

const controller = createInfraTopologyController();
const selectedNodeId = ref<TopologyNodeId>("worker");
const canvasWrapRef = ref<HTMLElement | null>(null);
const envFilter = ref("");
const clientHydrated = ref(false);
let resizeObserver: ResizeObserver | null = null;
let didInitialFit = false;

// Read already-cached Overview reactively (zero extra network requests) so the
// Discord node can display live Gateway / Active VC status when available.
const cachedOverview = computed(() => {
    if (!clientHydrated.value) {
        return null;
    }
    void adminClientCache.getRevision();
    return adminClientCache.getOverview();
});

const graph = computed(() =>
    buildInfraTopologyGraph({
        core: props.core,
        web: props.web,
        overview: cachedOverview.value,
        snapshotNowMs: props.snapshotNowMs,
    }),
);

const selectedNode = computed(
    () => graph.value.nodes.find((n) => n.id === selectedNodeId.value) ?? graph.value.nodes[0],
);

const worldWidth = computed(() => graph.value.bounds.right + 48);
const worldHeight = computed(() => graph.value.bounds.bottom + 48);

const coreLoadSummaryText = computed(() => {
    const s = props.coreLoadSummary;
    if (!s) {
        return props.coreLoadLoading ? "Loading..." : "No samples";
    }
    const parts: string[] = [];
    if (s.latestCpu !== null) {
        parts.push(`${s.latestCpu.toFixed(3)} vCPU`);
    }
    if (s.latestMemMb !== null) {
        parts.push(`${formatNumber(s.latestMemMb)} MB`);
    }
    return parts.join(" · ");
});

function isEdgeHighlighted(edge: TopologyEdge): boolean {
    return edge.from === selectedNodeId.value || edge.to === selectedNodeId.value;
}

function fitFocusView(): void {
    if (props.pending || !canvasWrapRef.value) {
        return;
    }
    const compact = canvasWrapRef.value.clientWidth < 640;
    const fitted = controller.fit(graph.value.bounds, {
        padding: compact
            ? { top: 20, right: 16, bottom: 52, left: 16 }
            : { top: 28, right: 28, bottom: 56, left: 28 },
        maxZoom: 1,
    });
    if (fitted) {
        didInitialFit = true;
    }
}

function scheduleFit(): void {
    if (!import.meta.client || props.pending) {
        return;
    }
    void nextTick(() => {
        requestAnimationFrame(() => {
            fitFocusView();
        });
    });
}

function handleZoomIn(): void {
    controller.zoomBy(1.2);
}

function handleZoomOut(): void {
    controller.zoomBy(0.82);
}

function handleValueChange(next: string | null): void {
    if (next === null) {
        return;
    }
    const found = graph.value.nodes.find((n) => n.id === next);
    if (found) {
        selectedNodeId.value = found.id;
    }
}

watch(
    () => props.pending,
    (isPending) => {
        if (!isPending) {
            scheduleFit();
        }
    },
);

watch(canvasWrapRef, (el) => {
    resizeObserver?.disconnect();
    resizeObserver = null;
    if (!el || typeof ResizeObserver === "undefined") {
        return;
    }
    let lastWidth = 0;
    resizeObserver = new ResizeObserver((entries) => {
        const width = Math.round(entries[0]?.contentRect.width ?? 0);
        if (width <= 0) {
            return;
        }
        if (!didInitialFit || Math.abs(width - lastWidth) >= 24) {
            lastWidth = width;
            fitFocusView();
        }
    });
    resizeObserver.observe(el);
    scheduleFit();
});

onMounted(() => {
    clientHydrated.value = true;
    scheduleFit();
});

onBeforeUnmount(() => {
    resizeObserver?.disconnect();
    resizeObserver = null;
});

const filteredEnvKeys = computed(() => {
    const keys = props.core?.env_keys.keys ?? [];
    const q = envFilter.value.trim().toLowerCase();
    const list = q ? keys.filter((k) => k.toLowerCase().includes(q)) : keys;
    return list.map((key) => ({
        key,
        group: key.startsWith("RAILWAY_") ? "Platform" : "App",
    }));
});
</script>

<template>
    <div v-if="pending" class="grid flex-1 grid-cols-1 gap-5 p-4 sm:p-6 xl:grid-cols-[1fr_21rem]">
        <USkeleton class="min-h-104 w-full rounded-xl" />
        <div class="space-y-3">
            <USkeleton class="h-6 w-36 rounded" />
            <USkeleton v-for="n in 6" :key="n" class="h-7 w-full rounded" />
        </div>
    </div>

    <div
        v-else
        class="grid flex-1 grid-cols-1 divide-y divide-neutral-200 xl:grid-cols-[minmax(0,1fr)_21rem] xl:divide-x xl:divide-y-0 dark:divide-neutral-800"
    >
        <!-- Left: Full-bleed flat monochrome UI SDK Node Graph Canvas -->
        <div ref="canvasWrapRef" class="relative flex min-h-72 flex-col sm:min-h-96 xl:min-h-128">
            <InfraTopology
                :value="selectedNodeId"
                :controller="controller"
                @update:value="handleValueChange"
            >
                <InfraTopologyFrame
                    aria-label="Infrastructure topology graph. Drag to pan, pinch or scroll with Ctrl to zoom, and use arrow keys to move between nodes."
                    class="group/canvas relative flex-1 cursor-grab select-none bg-neutral-50/50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 data-panning:cursor-grabbing dark:bg-black/35 dark:focus-visible:outline-white"
                >
                    <InfraTopologyWorld>
                        <div
                            class="relative"
                            :style="{ width: `${worldWidth}px`, height: `${worldHeight}px` }"
                        >
                            <!-- SVG Bezier Connections -->
                            <svg
                                :width="worldWidth"
                                :height="worldHeight"
                                :viewBox="`0 0 ${worldWidth} ${worldHeight}`"
                                class="pointer-events-none absolute inset-0 overflow-visible"
                                aria-hidden="true"
                            >
                                <g v-for="edge in graph.edges" :key="edge.id">
                                    <path
                                        :d="edge.path"
                                        fill="none"
                                        :stroke="
                                            isEdgeHighlighted(edge)
                                                ? 'var(--ui-text-highlighted)'
                                                : 'var(--ui-border-accented)'
                                        "
                                        :stroke-width="isEdgeHighlighted(edge) ? 1.75 : 1.25"
                                        :stroke-dasharray="edge.dashed ? '4 3' : undefined"
                                    />
                                </g>
                            </svg>

                            <!-- Edge Protocol Labels -->
                            <span
                                v-for="edge in graph.edges"
                                :key="`lbl-${edge.id}`"
                                aria-hidden="true"
                                class="font-id pointer-events-none absolute -translate-x-1/2 -translate-y-1/2 rounded border px-1.5 py-0.5 text-[10px]/3 whitespace-nowrap"
                                :class="
                                    isEdgeHighlighted(edge)
                                        ? 'border-neutral-400 bg-white text-neutral-900 dark:border-neutral-600 dark:bg-neutral-950 dark:text-neutral-100'
                                        : 'border-neutral-200 bg-white text-neutral-500 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-400'
                                "
                                :style="{
                                    left: `${edge.labelX}px`,
                                    top: `${edge.labelY}px`,
                                }"
                            >
                                {{ edge.bidirectional ? `⇄ ${edge.label}` : edge.label }}
                            </span>

                            <!-- Interactive Node Cards -->
                            <InfraTopologyNode
                                v-for="node in graph.nodes"
                                :key="node.id"
                                :value="node.id"
                                :data-node-id="node.id"
                                class="absolute flex cursor-pointer flex-col justify-between rounded-xl border border-neutral-200 bg-white px-3.5 py-2.5 text-left transition-colors hover:border-neutral-400 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 data-selected:border-neutral-950 data-selected:ring-1 data-selected:ring-neutral-950 dark:border-neutral-800 dark:bg-neutral-950 dark:hover:border-neutral-600 dark:focus-visible:outline-white dark:data-selected:border-white dark:data-selected:ring-white"
                                :style="{
                                    left: `${node.x}px`,
                                    top: `${node.y}px`,
                                    width: `${node.width}px`,
                                    height: `${node.height}px`,
                                }"
                            >
                                <div class="flex items-center justify-between gap-2">
                                    <div class="flex min-w-0 items-center gap-2">
                                        <UIcon
                                            :name="node.icon"
                                            class="size-4 shrink-0 text-neutral-600 dark:text-neutral-400"
                                            aria-hidden="true"
                                        />
                                        <span
                                            class="truncate text-[13px]/4 font-semibold text-neutral-950 dark:text-white"
                                        >
                                            {{ node.title }}
                                        </span>
                                    </div>
                                    <span
                                        class="size-2 shrink-0 rounded-full"
                                        :class="node.statusDotClass"
                                        aria-hidden="true"
                                    />
                                </div>

                                <div class="space-y-1">
                                    <p
                                        class="truncate text-[11px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                                    >
                                        {{ node.metric }}
                                    </p>
                                    <div
                                        v-if="node.usageRatio !== undefined"
                                        class="h-1 w-full overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
                                        aria-hidden="true"
                                    >
                                        <div
                                            class="h-full rounded-full"
                                            :class="
                                                node.usageWarning
                                                    ? 'bg-amber-500'
                                                    : 'bg-neutral-800 dark:bg-neutral-200'
                                            "
                                            :style="{
                                                width: `${Math.min(100, Math.max(2, Math.round(node.usageRatio * 100)))}%`,
                                            }"
                                        />
                                    </div>
                                </div>
                            </InfraTopologyNode>
                        </div>
                    </InfraTopologyWorld>

                    <!-- Minimal Monochrome Canvas Controls (no zoom % clutter) -->
                    <div
                        data-topology-toolbar="true"
                        class="absolute inset-s-3 bottom-3 z-10 inline-flex items-center gap-0.5 rounded-lg border border-neutral-200 bg-white/95 p-0.5 shadow-xs backdrop-blur-xs dark:border-neutral-800 dark:bg-neutral-950/95"
                    >
                        <UButton
                            icon="i-ph-minus"
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            square
                            aria-label="Zoom out"
                            @click="handleZoomOut"
                        />
                        <UButton
                            icon="i-ph-plus"
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            square
                            aria-label="Zoom in"
                            @click="handleZoomIn"
                        />
                        <span
                            class="mx-0.5 h-3.5 w-px bg-neutral-200 dark:bg-neutral-800"
                            aria-hidden="true"
                        />
                        <UButton
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            label="Fit"
                            @click="fitFocusView"
                        />
                    </div>
                </InfraTopologyFrame>
            </InfraTopology>
        </div>

        <!-- Right: Data-Driven Node Inspector -->
        <aside
            v-if="selectedNode"
            aria-label="Selected node details"
            class="flex flex-col bg-white p-4 sm:p-5 dark:bg-neutral-950"
        >
            <div
                class="flex items-start justify-between gap-3 border-b border-neutral-100 pb-4 dark:border-neutral-900"
            >
                <div class="min-w-0">
                    <div class="flex items-center gap-2">
                        <span
                            class="size-2 shrink-0 rounded-full"
                            :class="selectedNode.statusDotClass"
                            aria-hidden="true"
                        />
                        <h2
                            class="truncate text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                        >
                            {{ selectedNode.title }}
                        </h2>
                    </div>
                    <p
                        class="font-id mt-1 truncate text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                    >
                        {{ selectedNode.subtitle }}
                    </p>
                </div>

                <a
                    v-if="selectedNode.inspector.externalLink"
                    :href="selectedNode.inspector.externalLink.url"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex shrink-0 items-center gap-1 rounded-md px-2 py-1 text-[12px]/4 font-medium text-neutral-600 transition-colors hover:bg-neutral-100 hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:hover:bg-neutral-900 dark:hover:text-white dark:focus-visible:outline-white"
                >
                    <span>{{ selectedNode.inspector.externalLink.label }}</span>
                    <UIcon name="i-ph-arrow-up-right" class="size-3.5" />
                </a>
            </div>

            <div class="mt-4 space-y-5">
                <p
                    v-if="selectedNode.inspector.emptyMessage"
                    class="text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    {{ selectedNode.inspector.emptyMessage }}
                </p>

                <!-- Optional Status Banner (e.g. Core latest deploy + Runtime logs shortcut) -->
                <div
                    v-if="selectedNode.inspector.banner"
                    class="flex items-center justify-between gap-2 rounded-lg border border-neutral-200 bg-neutral-50/70 px-3 py-2 text-[12px]/4 dark:border-neutral-800 dark:bg-neutral-900/50"
                >
                    <span class="inline-flex items-center gap-1.5 font-medium">
                        <span
                            class="size-1.5 rounded-full"
                            :class="selectedNode.inspector.banner.statusDotClass"
                        />
                        <span class="text-neutral-900 dark:text-neutral-100">
                            {{ selectedNode.inspector.banner.statusLabel }}
                        </span>
                    </span>
                    <UButton
                        v-if="selectedNode.inspector.banner.action"
                        color="neutral"
                        variant="ghost"
                        size="xs"
                        :icon="selectedNode.inspector.banner.action.icon"
                        :label="selectedNode.inspector.banner.action.label"
                        @click="
                            emit(
                                'inspectLogs',
                                selectedNode.inspector.banner.action.deploymentId,
                                selectedNode.inspector.banner.action.logType,
                            )
                        "
                    />
                </div>

                <!-- Optional Capacity Meter (e.g. D1, Persistent Volume) -->
                <div v-if="selectedNode.inspector.meter">
                    <div class="flex items-baseline justify-between gap-2">
                        <span class="text-micro text-neutral-500 dark:text-neutral-400">
                            {{ selectedNode.inspector.meter.label }}
                        </span>
                        <span
                            class="text-[12px]/4 font-medium tabular-nums"
                            :class="
                                selectedNode.inspector.meter.warning
                                    ? 'text-amber-700 dark:text-amber-400'
                                    : 'text-neutral-600 dark:text-neutral-300'
                            "
                        >
                            {{ selectedNode.inspector.meter.percentText }}
                        </span>
                    </div>
                    <p
                        class="mt-2 text-[22px]/7 font-semibold tracking-tight tabular-nums text-neutral-950 dark:text-white"
                    >
                        <span class="text-trim">{{ selectedNode.inspector.meter.valueText }}</span>
                        <span
                            class="ms-1 text-[13px]/5 font-normal text-neutral-500 dark:text-neutral-400"
                        >
                            {{ selectedNode.inspector.meter.unitText }}
                        </span>
                    </p>
                    <UProgress
                        :model-value="selectedNode.inspector.meter.ratio"
                        :max="100"
                        :color="selectedNode.inspector.meter.warning ? 'warning' : 'neutral'"
                        size="sm"
                        class="mt-3"
                        :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                    />
                </div>

                <!-- Key-Value Metadata Rows -->
                <dl
                    v-if="selectedNode.inspector.rows && selectedNode.inspector.rows.length > 0"
                    class="space-y-2.5 text-[13px]/5"
                >
                    <div
                        v-for="row in selectedNode.inspector.rows"
                        :key="row.label"
                        class="flex items-baseline justify-between gap-4"
                    >
                        <dt class="shrink-0 text-neutral-500 dark:text-neutral-400">
                            {{ row.label }}
                        </dt>
                        <dd
                            class="truncate text-right tabular-nums"
                            :class="[
                                row.mono ? 'font-id' : '',
                                row.tone === 'error'
                                    ? 'text-rose-700 dark:text-rose-400'
                                    : 'text-neutral-950 dark:text-white',
                            ]"
                            :title="row.title ?? row.value"
                        >
                            {{ row.value }}
                        </dd>
                    </div>
                </dl>

                <!-- Optional Note -->
                <p
                    v-if="selectedNode.inspector.note"
                    class="text-[12px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    {{ selectedNode.inspector.note }}
                </p>

                <!-- Optional Structured List (Bindings / Integrations) -->
                <div
                    v-if="selectedNode.inspector.list"
                    class="border-t border-neutral-100 pt-4 dark:border-neutral-900"
                >
                    <div class="mb-2 flex items-baseline justify-between gap-2">
                        <h3 class="text-micro text-neutral-500 dark:text-neutral-400">
                            {{ selectedNode.inspector.list.title }}
                        </h3>
                        <span
                            v-if="selectedNode.inspector.list.countLabel"
                            class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ selectedNode.inspector.list.countLabel }}
                        </span>
                    </div>
                    <ul class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <li
                            v-for="item in selectedNode.inspector.list.items"
                            :key="item.label"
                            class="flex items-center justify-between gap-3 py-1.5 text-[12px]/5 last:pb-0"
                        >
                            <span
                                class="truncate"
                                :class="
                                    item.mono
                                        ? 'font-id text-neutral-900 dark:text-neutral-100'
                                        : 'text-neutral-700 dark:text-neutral-300'
                                "
                            >
                                {{ item.label }}
                            </span>
                            <span
                                class="inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                            >
                                <span
                                    v-if="item.dotClass"
                                    class="size-1.5 rounded-full"
                                    :class="item.dotClass"
                                />
                                <span>{{ item.detail }}</span>
                            </span>
                        </li>
                    </ul>
                </div>

                <!-- Optional Core 1h Load Chart (scoped cleanly to Core Service inspector) -->
                <div
                    v-if="selectedNode.inspector.showCoreLoad && core?.configured"
                    class="border-t border-neutral-100 pt-4 dark:border-neutral-900"
                >
                    <div class="mb-2 flex items-baseline justify-between gap-2">
                        <h3 class="text-micro text-neutral-500 dark:text-neutral-400">
                            Core load (1h)
                        </h3>
                        <span
                            class="truncate text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ coreLoadSummaryText }}
                        </span>
                    </div>

                    <LineChart
                        title="CPU & Memory"
                        :subtitle="timeZoneLabel ? `Last 1h · ${timeZoneLabel}` : 'Last 1h'"
                        :labels="coreLoadLabels ?? []"
                        :series="coreLoadSeries ?? []"
                        unit="vCPU"
                        right-unit="GB"
                        :markers="coreLoadMarkers ?? []"
                        marker-legend-label="Deploy"
                        :interactive-legend="false"
                        :aspect-width="296"
                        :height="112"
                        :loading="Boolean(coreLoadLoading)"
                        embedded
                    />

                    <div class="mt-2 flex justify-end">
                        <ULink
                            to="/admin/cost"
                            class="inline-flex items-center gap-1 rounded text-[12px]/4 font-medium text-neutral-500 transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:hover:text-white dark:focus-visible:outline-white"
                        >
                            <span>Billing &amp; ranges</span>
                            <UIcon name="i-ph-arrow-right" class="size-3" />
                        </ULink>
                    </div>
                </div>

                <!-- Core Searchable Environment Variable Keys (values hidden) -->
                <div
                    v-if="selectedNode.inspector.showCoreEnvKeys && core"
                    class="border-t border-neutral-100 pt-4 dark:border-neutral-900"
                >
                    <div class="mb-2.5 flex items-baseline justify-between gap-2">
                        <h3 class="text-micro text-neutral-500 dark:text-neutral-400">Env keys</h3>
                        <span
                            class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{
                                core.env_keys.available
                                    ? `${formatNumber(core.env_keys.total_count)} · values hidden`
                                    : "Unavailable"
                            }}
                        </span>
                    </div>

                    <template v-if="core.env_keys.available">
                        <UInput
                            v-if="core.env_keys.total_count > 6"
                            v-model="envFilter"
                            size="sm"
                            color="neutral"
                            variant="outline"
                            icon="i-ph-magnifying-glass"
                            placeholder="Filter keys..."
                            aria-label="Filter environment variable keys"
                            class="mb-2.5 w-full"
                        />

                        <div
                            v-if="filteredEnvKeys.length > 0"
                            tabindex="0"
                            role="region"
                            aria-label="Environment variable keys"
                            class="max-h-44 overflow-y-auto focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                        >
                            <ul class="divide-y divide-neutral-100 dark:divide-neutral-900">
                                <li
                                    v-for="item in filteredEnvKeys"
                                    :key="item.key"
                                    class="flex items-center justify-between gap-2 py-1.5 text-[12px]/4 last:pb-0"
                                >
                                    <span
                                        class="font-id truncate text-neutral-900 dark:text-neutral-100"
                                    >
                                        {{ item.key }}
                                    </span>
                                    <span class="shrink-0 text-neutral-500 dark:text-neutral-400">
                                        {{ item.group }}
                                    </span>
                                </li>
                            </ul>
                        </div>
                        <p v-else class="text-[12px]/5 text-neutral-500 dark:text-neutral-400">
                            No matching variable keys.
                        </p>
                    </template>
                    <p v-else class="text-[12px]/5 text-neutral-500 dark:text-neutral-400">
                        {{ core.env_keys.error ?? "Environment variable keys unavailable." }}
                    </p>
                </div>
            </div>
        </aside>
    </div>
</template>
