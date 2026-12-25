<script setup lang="ts">
import type {
    CloudflareInfraSnapshot,
    InfraLogType,
    InfraScope,
    RailwayInfraSnapshot,
} from "~~/shared/types/infra";
import {
    formatBytes,
    formatCompactNumber,
    formatDeploymentStatus,
    formatNumber,
    formatPercent,
    formatRelativeTime,
} from "~~/shared/utils/format";

import {
    deploymentStatusDotClass,
    formatBuilderLabel,
    formatRestartPolicy,
} from "~/utils/infra-styles";
import { buildInfraTopologyGraph, defaultTopologyNodeForScope } from "~/utils/infra-topology-graph";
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
    selectedScope: InfraScope;
    pending: boolean;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    inspectLogs: [deploymentId: string, logType: InfraLogType];
}>();

const controller = createInfraTopologyController();
const selectedNodeId = ref<TopologyNodeId>(defaultTopologyNodeForScope(props.selectedScope));
const canvasWrapRef = ref<HTMLElement | null>(null);
const zoomPct = ref(100);
const envFilter = ref("");
let resizeObserver: ResizeObserver | null = null;
let didInitialFit = false;

const graph = computed(() =>
    buildInfraTopologyGraph({
        core: props.core,
        web: props.web,
        scope: props.selectedScope,
        snapshotNowMs: props.snapshotNowMs,
    }),
);

const selectedNode = computed(
    () => graph.value.nodes.find((n) => n.id === selectedNodeId.value) ?? graph.value.nodes[0],
);

const worldWidth = computed(() => graph.value.bounds.right + 48);
const worldHeight = computed(() => graph.value.bounds.bottom + 48);

function isEdgeHighlighted(edge: TopologyEdge): boolean {
    if (edge.dimmed) {
        return false;
    }
    return edge.from === selectedNodeId.value || edge.to === selectedNodeId.value;
}

function fitFocusView(): void {
    if (props.pending || !canvasWrapRef.value) {
        return;
    }
    const fitted = controller.fit(graph.value.focusBounds, {
        padding: { top: 28, right: 28, bottom: 56, left: 28 },
        maxZoom: 1,
    });
    if (!fitted) {
        return;
    }
    didInitialFit = true;
    const vp = controller.getViewport();
    if (vp && Number.isFinite(vp.zoom)) {
        zoomPct.value = Math.round(vp.zoom * 100);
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

function handleResetZoom(): void {
    controller.zoomTo(1);
}

function handleViewportChange(vp: { zoom: number }): void {
    zoomPct.value = Math.round(vp.zoom * 100);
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
    () => props.selectedScope,
    (scope) => {
        const current = graph.value.nodes.find((n) => n.id === selectedNodeId.value);
        if (!current || current.dimmed) {
            selectedNodeId.value = defaultTopologyNodeForScope(scope);
        }
        scheduleFit();
    },
);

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
    scheduleFit();
});

onBeforeUnmount(() => {
    resizeObserver?.disconnect();
    resizeObserver = null;
});

// Core inspector helpers
const filteredEnvKeys = computed(() => {
    const keys = props.core?.env_keys.keys ?? [];
    const q = envFilter.value.trim().toLowerCase();
    const list = q ? keys.filter((k) => k.toLowerCase().includes(q)) : keys;
    return list.map((key) => ({
        key,
        group: key.startsWith("RAILWAY_") ? "Platform" : "App",
    }));
});

const replicaSummary = computed(() => {
    const svc = props.core?.service;
    if (!svc) {
        return "-";
    }
    const running = svc.running_instances.filter(
        (i) => i.status.toUpperCase() === "RUNNING",
    ).length;
    const total = svc.running_instances.length;
    if (total > 0 && svc.configured_replicas !== null) {
        return `${running} running / ${svc.configured_replicas} configured`;
    }
    if (total > 0) {
        return `${running} / ${total} running`;
    }
    if (svc.configured_replicas !== null) {
        return `${svc.configured_replicas} configured`;
    }
    return "-";
});

const rolloutSummary = computed(() => {
    const svc = props.core?.service;
    if (!svc) {
        return "-";
    }
    const parts: string[] = [];
    if (svc.draining_seconds !== null) {
        parts.push(`${svc.draining_seconds}s drain`);
    }
    if (svc.overlap_seconds !== null) {
        parts.push(`${svc.overlap_seconds}s overlap`);
    }
    return parts.join(" · ") || "Default";
});

const healthcheckSummary = computed(() => {
    const svc = props.core?.service;
    if (!svc?.healthcheck_path) {
        return "None";
    }
    if (svc.healthcheck_timeout !== null) {
        return `${svc.healthcheck_path} (${svc.healthcheck_timeout}s)`;
    }
    return svc.healthcheck_path;
});
</script>

<template>
    <div v-if="pending" class="grid flex-1 grid-cols-1 gap-5 p-4 sm:p-5 xl:grid-cols-[1fr_21rem]">
        <USkeleton class="min-h-104 w-full rounded-xl" />
        <div class="space-y-3">
            <USkeleton class="h-6 w-36 rounded" />
            <USkeleton v-for="n in 6" :key="n" class="h-7 w-full rounded" />
        </div>
    </div>

    <div
        v-else
        class="grid flex-1 grid-cols-1 divide-y divide-neutral-200 xl:grid-cols-[minmax(0,1fr)_22rem] xl:divide-x xl:divide-y-0 dark:divide-neutral-800"
    >
        <!-- Left: Interactive UI SDK Node Graph Canvas -->
        <div ref="canvasWrapRef" class="relative flex min-h-104 flex-col xl:min-h-124">
            <InfraTopology
                :value="selectedNodeId"
                :controller="controller"
                @update:value="handleValueChange"
                @viewport-change="handleViewportChange"
            >
                <InfraTopologyFrame
                    aria-label="Infrastructure topology graph. Drag to pan, scroll or press plus and minus to zoom, and use arrow keys to move between nodes."
                    class="voicett-topology-canvas group/canvas relative flex-1 cursor-grab select-none bg-neutral-50/70 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 data-panning:cursor-grabbing dark:bg-black/50 dark:focus-visible:outline-white"
                >
                    <InfraTopologyWorld>
                        <div
                            data-topology-canvas-bg="true"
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
                                <g
                                    v-for="edge in graph.edges"
                                    :key="edge.id"
                                    :opacity="edge.dimmed ? 0.25 : 1"
                                >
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
                                    edge.dimmed
                                        ? 'border-neutral-200/70 bg-white/80 text-neutral-400 opacity-45 dark:border-neutral-800/70 dark:bg-neutral-950/80 dark:text-neutral-600'
                                        : isEdgeHighlighted(edge)
                                          ? 'border-neutral-400 bg-white text-neutral-900 dark:border-neutral-600 dark:bg-neutral-950 dark:text-neutral-100'
                                          : 'border-neutral-200 bg-white text-neutral-500 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-400'
                                "
                                :style="{
                                    left: `${edge.labelX}px`,
                                    top: `${edge.labelY}px`,
                                }"
                            >
                                {{ edge.label }}
                            </span>

                            <!-- Interactive Node Cards -->
                            <InfraTopologyNode
                                v-for="node in graph.nodes"
                                :key="node.id"
                                :value="node.id"
                                :data-node-id="node.id"
                                class="absolute flex cursor-pointer flex-col justify-between rounded-xl border bg-white px-3.5 py-2.5 text-left transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:bg-neutral-950 dark:focus-visible:outline-white"
                                :class="[
                                    node.dimmed ? 'opacity-40' : 'opacity-100',
                                    'border-neutral-200 hover:border-neutral-400 data-selected:border-neutral-950 data-selected:ring-1 data-selected:ring-neutral-950 dark:border-neutral-800 dark:hover:border-neutral-600 dark:data-selected:border-white dark:data-selected:ring-white',
                                ]"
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

                    <!-- Floating Monochrome Canvas Controls -->
                    <div
                        class="absolute bottom-3 inset-s-3 z-10 inline-flex items-center gap-0.5 rounded-lg border border-neutral-200 bg-white/95 p-0.5 shadow-xs backdrop-blur-xs dark:border-neutral-800 dark:bg-neutral-950/95"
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
                        <button
                            type="button"
                            class="min-w-11 cursor-pointer rounded-md px-1.5 py-1 text-center text-[11px]/4 font-medium tabular-nums text-neutral-600 transition-colors hover:bg-neutral-100 hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-neutral-950 dark:text-neutral-300 dark:hover:bg-neutral-900 dark:hover:text-white dark:focus-visible:outline-white"
                            aria-label="Reset zoom to 100%"
                            @click="handleResetZoom"
                        >
                            {{ zoomPct }}%
                        </button>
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

                    <span
                        class="pointer-events-none absolute bottom-3.5 inset-e-3.5 hidden text-[11px]/4 text-neutral-400 sm:inline dark:text-neutral-500"
                    >
                        Click a node to inspect · Drag to pan
                    </span>
                </InfraTopologyFrame>
            </InfraTopology>
        </div>

        <!-- Right: Context-Aware Node Inspector -->
        <aside
            aria-label="Selected node details"
            class="flex flex-col bg-white p-4 sm:p-5 dark:bg-neutral-950"
        >
            <div
                v-if="selectedNode"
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
                    v-if="
                        (selectedNodeId === 'core' || selectedNodeId === 'volume') &&
                        core?.dashboard_url
                    "
                    :href="core.dashboard_url"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex shrink-0 items-center gap-1 rounded-md px-2 py-1 text-[12px]/4 font-medium text-neutral-600 transition-colors hover:bg-neutral-100 hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:hover:bg-neutral-900 dark:hover:text-white dark:focus-visible:outline-white"
                >
                    <span>Railway</span>
                    <UIcon name="i-ph-arrow-up-right" class="size-3.5" />
                </a>
                <a
                    v-else-if="
                        (selectedNodeId === 'worker' ||
                            selectedNodeId === 'edge' ||
                            selectedNodeId === 'cron' ||
                            selectedNodeId === 'd1') &&
                        web?.dashboard_url
                    "
                    :href="web.dashboard_url"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex shrink-0 items-center gap-1 rounded-md px-2 py-1 text-[12px]/4 font-medium text-neutral-600 transition-colors hover:bg-neutral-100 hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:hover:bg-neutral-900 dark:hover:text-white dark:focus-visible:outline-white"
                >
                    <span>Cloudflare</span>
                    <UIcon name="i-ph-arrow-up-right" class="size-3.5" />
                </a>
            </div>

            <!-- Node Inspector Body: Web Worker -->
            <div v-if="selectedNodeId === 'worker'" class="mt-4 space-y-5">
                <template v-if="web">
                    <dl class="space-y-2.5 text-[13px]/5">
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Plan</dt>
                            <dd class="text-neutral-950 dark:text-white">
                                {{ web.plan === "paid" ? "Workers Paid" : "Workers Free" }}
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Placement</dt>
                            <dd class="text-neutral-950 dark:text-white">
                                {{
                                    web.placement_mode === "smart"
                                        ? "Smart Placement"
                                        : (web.placement_mode ?? "Smart Placement")
                                }}
                            </dd>
                        </div>
                        <div
                            v-if="web.compatibility_date"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="text-neutral-500 dark:text-neutral-400">Compatibility</dt>
                            <dd class="font-id whitespace-nowrap text-neutral-950 dark:text-white">
                                {{ web.compatibility_date }}
                            </dd>
                        </div>
                        <div
                            v-if="web.worker_summary"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="text-neutral-500 dark:text-neutral-400">CPU (month)</dt>
                            <dd
                                class="whitespace-nowrap tabular-nums text-neutral-950 dark:text-white"
                            >
                                p50 {{ web.worker_summary.cpu_p50_ms.toFixed(1) }} ms · p99
                                {{ web.worker_summary.cpu_p99_ms.toFixed(1) }} ms
                            </dd>
                        </div>
                        <div
                            v-if="web.worker_summary"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="text-neutral-500 dark:text-neutral-400">Requests (month)</dt>
                            <dd
                                class="whitespace-nowrap tabular-nums text-neutral-950 dark:text-white"
                            >
                                {{ formatCompactNumber(web.worker_summary.requests) }}
                                <span
                                    v-if="web.worker_summary.errors > 0"
                                    class="text-rose-700 dark:text-rose-400"
                                >
                                    · {{ formatNumber(web.worker_summary.errors) }} err
                                </span>
                            </dd>
                        </div>
                        <div
                            v-if="web.latest_deployment"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="text-neutral-500 dark:text-neutral-400">Last deploy</dt>
                            <dd
                                class="whitespace-nowrap tabular-nums text-neutral-950 dark:text-white"
                            >
                                {{
                                    formatRelativeTime(
                                        web.latest_deployment.created_at,
                                        snapshotNowMs,
                                    )
                                }}
                            </dd>
                        </div>
                    </dl>

                    <p
                        v-if="web.settings_error"
                        class="text-[12px]/5 text-neutral-500 dark:text-neutral-400"
                    >
                        {{ web.settings_error }}
                    </p>

                    <div
                        v-if="web.bindings.length > 0"
                        class="border-t border-neutral-100 pt-4 dark:border-neutral-900"
                    >
                        <div class="mb-2 flex items-baseline justify-between gap-2">
                            <h3 class="text-micro text-neutral-500 dark:text-neutral-400">
                                Bindings
                            </h3>
                            <span
                                class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                {{ formatNumber(web.bindings.length) }}
                            </span>
                        </div>
                        <ul class="divide-y divide-neutral-100 dark:divide-neutral-900">
                            <li
                                v-for="binding in web.bindings"
                                :key="binding.name"
                                class="flex items-center justify-between gap-3 py-1.5 text-[12px]/5 last:pb-0"
                            >
                                <span
                                    class="font-id truncate text-neutral-900 dark:text-neutral-100"
                                >
                                    {{ binding.name }}
                                </span>
                                <span
                                    class="shrink-0 truncate text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ binding.detail ?? binding.type }}
                                </span>
                            </li>
                        </ul>
                    </div>
                </template>
                <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                    Web Worker telemetry is currently unavailable.
                </p>
            </div>

            <!-- Node Inspector Body: Edge -->
            <div v-else-if="selectedNodeId === 'edge'" class="mt-4 space-y-4">
                <dl class="space-y-2.5 text-[13px]/5">
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Custom domain</dt>
                        <dd class="font-id text-neutral-950 dark:text-white">voicett.liria.me</dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Target worker</dt>
                        <dd class="font-id text-neutral-950 dark:text-white">
                            {{ web?.script_name ?? "voicett-web" }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Public routes</dt>
                        <dd class="font-id text-neutral-950 dark:text-white">
                            /uptime, /changelog
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Admin &amp; MCP</dt>
                        <dd class="text-neutral-950 dark:text-white">Discord OAuth + OIDC</dd>
                    </div>
                </dl>
            </div>

            <!-- Node Inspector Body: Cron -->
            <div v-else-if="selectedNodeId === 'cron'" class="mt-4 space-y-4">
                <dl class="space-y-2.5 text-[13px]/5">
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Schedule</dt>
                        <dd class="font-id text-neutral-950 dark:text-white">
                            {{
                                web && web.cron_schedules.length > 0
                                    ? web.cron_schedules.join(", ")
                                    : "* * * * *"
                            }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Tasks</dt>
                        <dd class="text-right text-neutral-950 dark:text-white">
                            Uptime probe · Security audit
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Sleep-Safe</dt>
                        <dd class="text-neutral-950 dark:text-white">No TTS wake on probe</dd>
                    </div>
                </dl>
            </div>

            <!-- Node Inspector Body: D1 Database -->
            <div v-else-if="selectedNodeId === 'd1'" class="mt-4 space-y-4">
                <template v-if="web?.d1">
                    <div>
                        <div class="flex items-baseline justify-between gap-2">
                            <span class="text-micro text-neutral-500 dark:text-neutral-400">
                                Storage
                            </span>
                            <span
                                class="text-[12px]/4 font-medium tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                {{ formatPercent(web.d1.usage_ratio, 2) }}
                            </span>
                        </div>
                        <p
                            class="mt-2 text-[22px]/7 font-semibold tracking-tight tabular-nums text-neutral-950 dark:text-white"
                        >
                            <span class="text-trim">{{
                                formatBytes(web.d1.database_size_bytes)
                            }}</span>
                            <span
                                class="ms-1 text-[13px]/5 font-normal text-neutral-500 dark:text-neutral-400"
                            >
                                / {{ formatBytes(web.d1.storage_limit_bytes) }}
                            </span>
                        </p>
                        <UProgress
                            :model-value="Math.min(100, Math.round(web.d1.usage_ratio * 1000) / 10)"
                            :max="100"
                            color="neutral"
                            size="sm"
                            class="mt-3"
                            :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                        />
                    </div>
                    <dl class="space-y-2.5 pt-1 text-[13px]/5">
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Read queries</dt>
                            <dd class="tabular-nums text-neutral-950 dark:text-white">
                                {{ formatCompactNumber(web.d1.read_queries) }}
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Write queries</dt>
                            <dd class="tabular-nums text-neutral-950 dark:text-white">
                                {{ formatCompactNumber(web.d1.write_queries) }}
                            </dd>
                        </div>
                    </dl>
                </template>
                <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                    {{
                        web?.configured
                            ? "D1 storage metrics unavailable."
                            : "Configure CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID to inspect D1 storage metrics."
                    }}
                </p>
            </div>

            <!-- Node Inspector Body: Core · Railway -->
            <div v-else-if="selectedNodeId === 'core'" class="mt-4 space-y-5">
                <p
                    v-if="core && !core.configured"
                    class="text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    Configure Railway credentials (<code class="font-id">RAILWAY_API_TOKEN</code>,
                    project, environment, and service IDs) to inspect Core configuration.
                </p>

                <template v-else-if="core">
                    <div
                        v-if="core.latest_deployment"
                        class="flex items-center justify-between gap-2 rounded-lg border border-neutral-200 bg-neutral-50/70 px-3 py-2 text-[12px]/4 dark:border-neutral-800 dark:bg-neutral-900/50"
                    >
                        <span class="inline-flex items-center gap-1.5 font-medium">
                            <span
                                class="size-1.5 rounded-full"
                                :class="deploymentStatusDotClass(core.latest_deployment.status)"
                            />
                            <span class="text-neutral-900 dark:text-neutral-100">
                                {{ formatDeploymentStatus(core.latest_deployment.status) }}
                            </span>
                        </span>
                        <UButton
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            icon="i-ph-terminal-window"
                            label="Runtime logs"
                            @click="emit('inspectLogs', core.latest_deployment.id, 'runtime')"
                        />
                    </div>

                    <dl v-if="core.service" class="space-y-2 text-[13px]/5">
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Source</dt>
                            <dd
                                class="font-id truncate text-neutral-950 dark:text-white"
                                :title="
                                    core.service.source_repo ??
                                    core.service.source_image ??
                                    undefined
                                "
                            >
                                {{ core.service.source_repo ?? core.service.source_image ?? "-" }}
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Builder</dt>
                            <dd class="truncate text-neutral-950 dark:text-white">
                                {{
                                    formatBuilderLabel(
                                        core.service.builder,
                                        core.service.dockerfile_path,
                                    )
                                }}
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Region</dt>
                            <dd class="font-id truncate text-neutral-950 dark:text-white">
                                {{
                                    core.service.configured_regions.length > 0
                                        ? core.service.configured_regions.join(", ")
                                        : (core.service.region ?? "-")
                                }}
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Replicas</dt>
                            <dd class="tabular-nums text-neutral-950 dark:text-white">
                                {{ replicaSummary }}
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Healthcheck</dt>
                            <dd class="font-id whitespace-nowrap text-neutral-950 dark:text-white">
                                {{ healthcheckSummary }}
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Handoff</dt>
                            <dd class="tabular-nums text-neutral-950 dark:text-white">
                                {{ rolloutSummary }}
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Restart</dt>
                            <dd class="tabular-nums text-neutral-950 dark:text-white">
                                {{
                                    formatRestartPolicy(
                                        core.service.restart_policy_type,
                                        core.service.restart_policy_max_retries,
                                    )
                                }}
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">App sleep</dt>
                            <dd class="text-neutral-950 dark:text-white">
                                {{
                                    core.service.sleep_application === null
                                        ? "Unknown"
                                        : core.service.sleep_application
                                          ? "Enabled"
                                          : "Disabled"
                                }}
                            </dd>
                        </div>
                    </dl>
                    <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                        {{ core.error ?? "Service configuration unavailable." }}
                    </p>

                    <!-- Environment variable keys (values hidden) -->
                    <div class="border-t border-neutral-100 pt-4 dark:border-neutral-900">
                        <div class="mb-2.5 flex items-baseline justify-between gap-2">
                            <h3 class="text-micro text-neutral-500 dark:text-neutral-400">
                                Env keys
                            </h3>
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
                                        <span
                                            class="shrink-0 text-neutral-500 dark:text-neutral-400"
                                        >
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
                </template>
            </div>

            <!-- Node Inspector Body: Persistent Volume -->
            <div v-else-if="selectedNodeId === 'volume'" class="mt-4 space-y-4">
                <template v-if="core?.volume">
                    <div>
                        <div class="flex items-baseline justify-between gap-2">
                            <span class="text-micro text-neutral-500 dark:text-neutral-400">
                                Usage
                            </span>
                            <span
                                class="text-[12px]/4 font-medium tabular-nums"
                                :class="
                                    core.volume.usage_ratio > 0.85
                                        ? 'text-amber-700 dark:text-amber-400'
                                        : 'text-neutral-600 dark:text-neutral-300'
                                "
                            >
                                {{ formatPercent(core.volume.usage_ratio) }}
                            </span>
                        </div>
                        <p
                            class="mt-2 text-[22px]/7 font-semibold tracking-tight tabular-nums text-neutral-950 dark:text-white"
                        >
                            <span class="text-trim">{{
                                formatNumber(core.volume.current_size_mb)
                            }}</span>
                            <span
                                class="ms-1 text-[13px]/5 font-normal text-neutral-500 dark:text-neutral-400"
                            >
                                / {{ formatNumber(core.volume.size_mb) }} MB
                            </span>
                        </p>
                        <UProgress
                            :model-value="
                                Math.min(100, Math.round(core.volume.usage_ratio * 1000) / 10)
                            "
                            :max="100"
                            :color="core.volume.usage_ratio > 0.85 ? 'warning' : 'neutral'"
                            size="sm"
                            class="mt-3"
                            :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                        />
                    </div>
                    <dl class="space-y-2.5 pt-1 text-[13px]/5">
                        <div
                            v-if="core.volume.mount_path"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="text-neutral-500 dark:text-neutral-400">Mount path</dt>
                            <dd class="font-id text-neutral-950 dark:text-white">
                                {{ core.volume.mount_path }}
                            </dd>
                        </div>
                        <div
                            v-if="core.volume.name"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="text-neutral-500 dark:text-neutral-400">Name</dt>
                            <dd class="font-id text-neutral-950 dark:text-white">
                                {{ core.volume.name }}
                            </dd>
                        </div>
                        <div
                            v-if="core.volume.region"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="text-neutral-500 dark:text-neutral-400">Region</dt>
                            <dd class="font-id text-neutral-950 dark:text-white">
                                {{ core.volume.region }}
                            </dd>
                        </div>
                        <div
                            v-if="core.volume.state"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="text-neutral-500 dark:text-neutral-400">State</dt>
                            <dd class="text-neutral-950 dark:text-white">
                                {{ core.volume.state }}
                            </dd>
                        </div>
                    </dl>
                </template>
                <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                    {{ core?.volume_error ?? "Volume not configured." }}
                </p>
            </div>

            <!-- Node Inspector Body: External Integrations -->
            <div v-else-if="selectedNodeId === 'integrations'" class="mt-4">
                <ul
                    v-if="web && web.integrations.length > 0"
                    class="divide-y divide-neutral-100 dark:divide-neutral-900"
                >
                    <li
                        v-for="item in web.integrations"
                        :key="item.id"
                        class="flex items-center justify-between gap-3 py-2.5 text-[13px]/5 first:pt-0 last:pb-0"
                    >
                        <span class="text-neutral-700 dark:text-neutral-300">
                            {{ item.label }}
                        </span>
                        <span
                            class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                        >
                            <span
                                class="size-1.5 rounded-full"
                                :class="
                                    item.configured
                                        ? 'bg-emerald-500'
                                        : 'bg-neutral-300 dark:bg-neutral-700'
                                "
                            />
                            <span>{{ item.detail ?? (item.configured ? "Set" : "Unset") }}</span>
                        </span>
                    </li>
                </ul>
                <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                    Integration status unavailable.
                </p>
            </div>
        </aside>
    </div>
</template>
