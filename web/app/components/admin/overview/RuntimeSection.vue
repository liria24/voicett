<script setup lang="ts">
import { computed } from "vue";
import type { DistributionSegment } from "~/components/BarDistribution.vue";
import type { AdminOverviewResponse } from "~~/shared/types/voicett";
import { formatBytes, formatNumber } from "~~/shared/utils/format";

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
        <section
            class="rounded-xl border border-neutral-200 bg-white p-5 lg:col-span-2 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">Runtime</h2>
                <span class="text-[13px] text-neutral-500 dark:text-neutral-400">
                    {{
                        rt
                            ? rt.residency.single_engine_active
                                ? "Single-engine lock"
                                : "384 MB limit"
                            : "\u00A0"
                    }}
                </span>
            </div>

            <div class="overflow-x-auto">
                <table class="w-full text-left text-[14px]">
                    <thead>
                        <tr
                            class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                        >
                            <th class="pb-2.5 pr-4 font-medium">Process</th>
                            <th class="pb-2.5 pr-4 font-medium">State</th>
                            <th class="pb-2.5 text-right font-medium sm:pr-4">Memory</th>
                            <th class="hidden pb-2.5 text-right font-medium sm:table-cell">
                                Detail
                            </th>
                        </tr>
                    </thead>
                    <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <tr v-for="row in runtimeRows" :key="row.name">
                            <td class="py-3 pr-4">
                                <p
                                    class="whitespace-nowrap font-medium text-neutral-950 dark:text-white"
                                >
                                    {{ row.name }}
                                </p>
                                <p
                                    class="mt-0.5 text-[13px] tabular-nums text-neutral-500 sm:hidden dark:text-neutral-400"
                                >
                                    {{ row.detail }}
                                </p>
                            </td>
                            <td class="whitespace-nowrap py-3 pr-4 text-[13px]">
                                <span class="inline-flex items-center gap-1.5">
                                    <span
                                        class="h-1.5 w-1.5 rounded-full"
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
                                class="whitespace-nowrap py-3 text-right font-medium tabular-nums text-neutral-950 sm:pr-4 dark:text-white"
                            >
                                {{ row.memory }}
                            </td>
                            <td
                                class="hidden whitespace-nowrap py-3 text-right text-[13px] tabular-nums text-neutral-500 sm:table-cell dark:text-neutral-400"
                            >
                                {{ row.detail }}
                            </td>
                        </tr>
                    </tbody>
                </table>
            </div>
        </section>

        <BarDistribution
            v-if="overview"
            title="Audio cache"
            :summary="`${formatBytes(overview.store.audio_cache.total_bytes)} / ${formatBytes(overview.audio_cache_max_bytes)}`"
            :footnote="`${formatNumber(overview.store.audio_cache.total_entries)} / ${formatNumber(overview.store.audio_cache.max_entries)} entries`"
            :segments="cacheSegments"
        />
        <section
            v-else
            class="flex flex-col rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
            aria-hidden="true"
        >
            <div class="mb-4 flex items-baseline justify-between">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Audio cache
                </h2>
                <span class="text-[13px] text-neutral-500 dark:text-neutral-400">-</span>
            </div>
            <USkeleton class="h-1.5 w-full rounded-full" />
            <div class="mt-4 flex-1 space-y-3">
                <USkeleton class="h-4 w-full rounded" />
                <USkeleton class="h-4 w-full rounded" />
                <USkeleton class="h-4 w-full rounded" />
            </div>
        </section>
    </div>
</template>
