<script setup lang="ts">
import type { AdminOverviewResponse } from "~~/shared/types/voicett";
import { formatBytes, formatNumber, formatPercent } from "~~/shared/utils/format";
import { buildPrewarmSummary } from "~~/shared/utils/prewarm-summary";

import type { DistributionSegment } from "~/components/BarDistribution.vue";

const props = defineProps<{
    overview: AdminOverviewResponse | null;
}>();

interface RuntimeRow {
    name: string;
    active: boolean;
    state: string;
    memory: string;
    detail: string;
}

const rt = computed(() => props.overview?.telemetry.runtime ?? null);

const prewarm24h = computed(() => buildPrewarmSummary(props.overview?.telemetry, "24h"));

const cacheSegments = computed<DistributionSegment[]>(() => {
    const cache = props.overview?.store.audio_cache;
    const maxBytes = props.overview?.audio_cache_max_bytes ?? 256 * 1024 * 1024;
    if (!cache) {
        return [];
    }
    const freeBytes = Math.max(0, maxBytes - cache.total_bytes);
    return [
        {
            id: "main",
            label: "Main LFU",
            detail: formatNumber(cache.main_entries),
            value: cache.main_bytes,
            displayValue: formatBytes(cache.main_bytes),
            colorClass: "bg-neutral-950 dark:bg-white",
        },
        {
            id: "window",
            label: "Window LRU",
            detail: formatNumber(cache.window_entries),
            value: cache.window_bytes,
            displayValue: formatBytes(cache.window_bytes),
            colorClass: "bg-neutral-400 dark:bg-neutral-500",
        },
        {
            id: "free",
            label: "Free",
            value: freeBytes,
            displayValue: formatBytes(freeBytes),
            colorClass: "bg-neutral-200 dark:bg-neutral-800",
        },
    ];
});

const runtimeRows = computed<RuntimeRow[]>(() => {
    const ov = props.overview;
    if (!ov || !rt.value) {
        return [
            { name: "Core", active: false, state: "-", memory: "-", detail: "-" },
            { name: "VOICEVOX", active: false, state: "-", memory: "-", detail: "-" },
            { name: "Open JTalk", active: false, state: "-", memory: "-", detail: "-" },
            { name: "Chibi-TTS", active: false, state: "-", memory: "-", detail: "-" },
        ];
    }
    const voicevoxParts = [
        `${rt.value.voicevox_loaded_slots} / ${rt.value.residency.policy.max_slots} slots`,
        `${rt.value.residency.policy.max_rss_mb} MB cap`,
        `${rt.value.residency.recent_vvms} recent VVMs (2m)`,
        `${ov.telemetry.current_window.vvm_loads} loads · ${ov.telemetry.current_window.vvm_evictions} evictions`,
    ];
    if (prewarm24h.value && prewarm24h.value.attempts > 0) {
        voicevoxParts.push(`${formatPercent(prewarm24h.value.hitRate, 0)} prewarm hit`);
    }
    const chibiRunning = rt.value.chibi_running ?? ov.chibi_loaded;
    const chibiRssMb = rt.value.chibi_rss_mb;
    const chibiMemory =
        chibiRunning && typeof chibiRssMb === "number" && chibiRssMb > 0
            ? `${chibiRssMb.toFixed(1)} MB`
            : "-";
    return [
        {
            name: "Core",
            active: true,
            state: "Running",
            memory: `${rt.value.parent_rss_mb.toFixed(1)} MB`,
            detail: rt.value.residency.child_budget_mb
                ? `${rt.value.residency.child_budget_mb} MB child budget`
                : "Auto budget",
        },
        {
            name: "VOICEVOX",
            active: rt.value.voicevox_running,
            state: rt.value.voicevox_running ? "Running" : "Sleep",
            memory: rt.value.voicevox_running ? `${rt.value.voicevox_rss_mb.toFixed(1)} MB` : "-",
            detail: voicevoxParts.join(" · "),
        },
        {
            name: "Open JTalk",
            active: rt.value.ojt_running,
            state: rt.value.ojt_running ? "Running" : "Sleep",
            memory: rt.value.ojt_running ? `${rt.value.ojt_rss_mb.toFixed(1)} MB` : "-",
            detail: rt.value.ojt_running ? "Active subprocess" : "On-demand subprocess",
        },
        {
            name: "Chibi-TTS",
            active: chibiRunning,
            state: chibiRunning ? "Running" : "Sleep",
            memory: chibiMemory,
            detail: chibiRunning ? "Active subprocess" : "On-demand subprocess",
        },
    ];
});

const runtimeCardMeta = computed<string | undefined>(() => {
    if (!rt.value) {
        return undefined;
    }
    if (rt.value.residency.single_engine_active) {
        return "Single-engine lock";
    }
    return rt.value.residency.child_budget_mb
        ? `${rt.value.residency.child_budget_mb} MB budget`
        : "Auto budget";
});
</script>

<template>
    <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
        <AdminCard title="Runtime" micro-subtitle="Subprocesses" :meta="runtimeCardMeta">
            <ul class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <li
                    v-for="row in runtimeRows"
                    :key="row.name"
                    class="flex items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                >
                    <div class="min-w-0 flex-1">
                        <div class="flex items-center gap-2">
                            <span
                                class="size-1.5 shrink-0 rounded-full"
                                :class="
                                    row.active
                                        ? 'bg-emerald-500'
                                        : 'bg-neutral-300 dark:bg-neutral-700'
                                "
                                aria-hidden="true"
                            />
                            <span
                                class="truncate text-[13px]/5 font-medium text-neutral-950 dark:text-white"
                            >
                                {{ row.name }}
                            </span>
                            <span
                                class="shrink-0 text-[12px]/4"
                                :class="
                                    row.active
                                        ? 'text-neutral-700 dark:text-neutral-300'
                                        : 'text-neutral-500 dark:text-neutral-400'
                                "
                            >
                                {{ row.state }}
                            </span>
                        </div>
                        <p
                            v-if="row.detail !== '-'"
                            class="mt-0.5 truncate ps-3.5 text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ row.detail }}
                        </p>
                    </div>

                    <span
                        class="shrink-0 whitespace-nowrap text-[13px]/5 font-medium tabular-nums"
                        :class="
                            row.memory === '-'
                                ? 'text-neutral-400 dark:text-neutral-600'
                                : 'text-neutral-950 dark:text-white'
                        "
                    >
                        {{ row.memory }}
                    </span>
                </li>
            </ul>
        </AdminCard>

        <BarDistribution
            v-if="overview"
            title="Audio cache"
            :summary="`${formatBytes(overview.store.audio_cache.total_bytes)} / ${formatBytes(overview.audio_cache_max_bytes)}`"
            :footnote="`${formatNumber(overview.store.audio_cache.total_entries)} / ${formatNumber(overview.store.audio_cache.max_entries)} entries`"
            :segments="cacheSegments"
        />
        <AdminCard v-else title="Audio cache" meta="-" class="flex flex-col" aria-hidden="true">
            <USkeleton class="h-1.5 w-full rounded-full" />
            <div class="mt-4 flex-1 space-y-3">
                <USkeleton class="h-4 w-full rounded" />
                <USkeleton class="h-4 w-full rounded" />
                <USkeleton class="h-4 w-full rounded" />
            </div>
        </AdminCard>
    </div>
</template>
