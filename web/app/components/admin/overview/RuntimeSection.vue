<script setup lang="ts">
import type { AdminOverviewResponse } from "~~/shared/types/voicett";
import { formatBytes, formatNumber } from "~~/shared/utils/format";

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
            detail: `${rt.value.voicevox_loaded_slots} / ${rt.value.residency.policy.max_slots} slots · ${rt.value.residency.policy.max_rss_mb} MB cap`,
        },
        {
            name: "Open JTalk",
            active: rt.value.ojt_running,
            state: rt.value.ojt_running ? "Running" : "Sleep",
            memory: rt.value.ojt_running ? `${rt.value.ojt_rss_mb.toFixed(1)} MB` : "-",
            detail: `${rt.value.residency.recent_vvms} recent VVMs (2m)`,
        },
        {
            name: "Chibi-TTS",
            active: ov.chibi_loaded,
            state: ov.chibi_loaded ? "Loaded" : "Idle",
            memory: ov.chibi_loaded ? "mmap" : "-",
            detail: `${ov.telemetry.current_window.vvm_loads} loads · ${ov.telemetry.current_window.vvm_evictions} evictions`,
        },
    ];
});
</script>

<template>
    <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-3">
        <AdminCard
            title="Runtime"
            micro-subtitle="Subprocesses"
            :meta="
                rt
                    ? rt.residency.single_engine_active
                        ? 'Single-engine lock'
                        : '384 MB limit'
                    : undefined
            "
            class="lg:col-span-2"
        >
            <AdminTable>
                <thead>
                    <tr>
                        <th class="pr-4">Process</th>
                        <th class="pr-4">State</th>
                        <th class="text-right @lg:pr-4">Memory</th>
                        <th class="hidden text-right @lg:table-cell">Detail</th>
                    </tr>
                </thead>
                <tbody>
                    <tr v-for="row in runtimeRows" :key="row.name">
                        <td class="py-3 pr-4 whitespace-nowrap">
                            <p class="font-medium text-neutral-950 dark:text-white">
                                {{ row.name }}
                            </p>
                            <p
                                class="mt-0.5 text-[12px]/4 tabular-nums text-neutral-500 @lg:hidden dark:text-neutral-400"
                            >
                                {{ row.detail }}
                            </p>
                        </td>
                        <td class="whitespace-nowrap py-3 pr-4 text-[13px]/5">
                            <span class="inline-flex items-center gap-1.5">
                                <span
                                    class="size-1.5 shrink-0 rounded-full"
                                    :class="
                                        row.active
                                            ? 'bg-emerald-500'
                                            : 'bg-neutral-300 dark:bg-neutral-700'
                                    "
                                />
                                <span
                                    :class="
                                        row.active
                                            ? 'text-neutral-950 dark:text-white'
                                            : 'text-neutral-500 dark:text-neutral-400'
                                    "
                                >
                                    {{ row.state }}
                                </span>
                            </span>
                        </td>
                        <td
                            class="whitespace-nowrap py-3 text-right font-medium tabular-nums text-neutral-950 @lg:pr-4 dark:text-white"
                        >
                            {{ row.memory }}
                        </td>
                        <td
                            class="hidden whitespace-nowrap py-3 text-right text-[13px]/5 tabular-nums text-neutral-500 @lg:table-cell dark:text-neutral-400"
                        >
                            {{ row.detail }}
                        </td>
                    </tr>
                </tbody>
            </AdminTable>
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
