<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import AdminShell from "../../components/AdminShell.vue";
import BarDistribution, { type DistributionSegment } from "../../components/BarDistribution.vue";
import LineChart, { type ChartSeries } from "../../components/LineChart.vue";
import StatCard from "../../components/StatCard.vue";
import type { OverviewEnvelope, OwnerProfile } from "../../types/dashboard";
import type { RailwayCostSnapshot } from "../../types/railway";
import type { AdminTimeSeriesResponse } from "../../types/voicett";
import {
    formatBytes,
    formatClockTime,
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatShortTime,
    formatTierLabel,
    formatUsd,
} from "../../utils/format";

const props = defineProps<{
    owner: OwnerProfile;
    initialOverview: OverviewEnvelope;
    initialSeries: AdminTimeSeriesResponse | null;
    initialRailway: RailwayCostSnapshot;
}>();

const envelope = ref<OverviewEnvelope>(props.initialOverview);
const series = ref<AdminTimeSeriesResponse | null>(props.initialSeries);
const railway = ref<RailwayCostSnapshot>(props.initialRailway);
const loading = ref(false);
const autoRefresh = ref(true);

let refreshTimer: ReturnType<typeof setInterval> | null = null;

async function refreshAll(): Promise<void> {
    if (loading.value) {
        return;
    }
    loading.value = true;
    try {
        const [ovRes, tsRes, rwRes] = await Promise.all([
            fetch("/api/admin/overview"),
            fetch("/api/admin/timeseries?range=24h"),
            fetch("/api/admin/railway?range=24h"),
        ]);
        if (ovRes.ok) {
            envelope.value = (await ovRes.json()) as OverviewEnvelope;
        }
        if (tsRes.ok) {
            series.value = (await tsRes.json()) as AdminTimeSeriesResponse;
        }
        if (rwRes.ok) {
            railway.value = (await rwRes.json()) as RailwayCostSnapshot;
        }
    } finally {
        loading.value = false;
    }
}

onMounted(() => {
    refreshTimer = setInterval(() => {
        if (autoRefresh.value) {
            void refreshAll();
        }
    }, 30_000);
});

onBeforeUnmount(() => {
    if (refreshTimer !== null) {
        clearInterval(refreshTimer);
        refreshTimer = null;
    }
});

const ov = computed(() => envelope.value.overview);
const rt = computed(() => ov.value?.telemetry.runtime ?? null);
const tierLabel = computed(() =>
    rt.value ? formatTierLabel(rt.value.residency.tier) : undefined,
);

const statusValue = computed(() => {
    if (ov.value?.discord_connected) {
        return "Online";
    }
    if (envelope.value.online) {
        return "Standby";
    }
    return "Offline";
});

const statusDot = computed<"online" | "warn" | "error">(() => {
    if (ov.value?.discord_connected) {
        return "online";
    }
    if (envelope.value.online) {
        return "warn";
    }
    return "error";
});

const requestsDetail = computed(() => {
    if (!ov.value) {
        return undefined;
    }
    const last24 = ov.value.telemetry.last_24h;
    const base = `${formatPercent(last24.cache_hit_rate)} cache · ${last24.p95_ms} ms p95`;
    return last24.errors > 0 ? `${base} · ${last24.errors} err` : base;
});

const monthlyDetail = computed(() => {
    if (!railway.value.available) {
        return railway.value.configured ? "Unavailable" : "Not configured";
    }
    const base = `${formatUsd(railway.value.current_cycle_usd)} MTD`;
    if (railway.value.volume) {
        return `${base} · ${Math.round(railway.value.volume.current_size_mb)}/${Math.round(railway.value.volume.size_mb)} MB`;
    }
    return base;
});

const chartLabels = computed(() =>
    (series.value?.buckets ?? []).map((b) => formatShortTime(b.window_start, "24h")),
);

const requestChartSeries = computed<ChartSeries[]>(() => [
    {
        id: "requests",
        label: "Total",
        color: "var(--chart-1)",
        values: (series.value?.buckets ?? []).map((b) => b.requests),
        fill: true,
    },
    {
        id: "cache_hits",
        label: "Cache hit",
        color: "var(--chart-hit)",
        values: (series.value?.buckets ?? []).map((b) => b.cache_hits),
    },
    {
        id: "errors",
        label: "Errors",
        color: "var(--chart-err)",
        values: (series.value?.buckets ?? []).map((b) => b.errors),
    },
]);

const rssChartSeries = computed<ChartSeries[]>(() => [
    {
        id: "parent",
        label: "Core",
        color: "var(--chart-1)",
        values: (series.value?.buckets ?? []).map((b) => b.peak_parent_rss_mb),
    },
    {
        id: "voicevox",
        label: "VOICEVOX",
        color: "var(--chart-2)",
        values: (series.value?.buckets ?? []).map((b) => b.peak_voicevox_rss_mb),
    },
    {
        id: "openjtalk",
        label: "Open JTalk",
        color: "var(--chart-3)",
        values: (series.value?.buckets ?? []).map((b) => b.peak_ojt_rss_mb),
        dashed: true,
    },
]);

const cacheSegments = computed<DistributionSegment[]>(() => {
    const cache = ov.value?.store.audio_cache;
    const maxBytes = ov.value?.audio_cache_max_bytes ?? 256 * 1024 * 1024;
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

interface RuntimeRow {
    name: string;
    active: boolean;
    state: string;
    memory: string;
    detail: string;
}

const runtimeRows = computed<RuntimeRow[]>(() => {
    if (!ov.value || !rt.value) {
        return [];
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
            active: ov.value.chibi_loaded,
            state: ov.value.chibi_loaded ? "Loaded" : "Idle",
            memory: ov.value.chibi_loaded ? "mmap" : "-",
            detail: `${ov.value.telemetry.current_window.vvm_loads} loads · ${ov.value.telemetry.current_window.vvm_evictions} evictions`,
        },
    ];
});
</script>

<template>
    <AdminShell
        :owner="props.owner"
        active-path="/admin"
        title="Overview"
        :loading="loading"
        :show-auto-refresh="true"
        :auto-refresh="autoRefresh"
        :last-updated="formatClockTime(envelope.checked_at)"
        @refresh="refreshAll"
        @update:auto-refresh="autoRefresh = $event"
    >
        <div
            v-if="!envelope.online || !ov"
            role="alert"
            class="mb-6 rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-[13px] text-rose-700 dark:border-rose-900/70 dark:bg-rose-950/50 dark:text-rose-300"
        >
            <span class="font-medium">Backend unreachable.</span>
            <span v-if="envelope.error" class="ml-1.5">{{ envelope.error }}</span>
        </div>

        <div
            class="grid grid-cols-1 gap-px overflow-hidden rounded-xl border border-neutral-200 bg-neutral-200 sm:grid-cols-2 lg:grid-cols-4 dark:border-neutral-800 dark:bg-neutral-800"
        >
            <StatCard
                label="Status"
                :value="statusValue"
                :status-dot="statusDot"
                :detail="
                    ov
                        ? `${formatDurationSeconds(ov.uptime_seconds)} uptime · ${envelope.latency_ms} ms`
                        : `${envelope.latency_ms} ms`
                "
            />
            <StatCard
                label="Active VCs"
                :value="ov ? formatNumber(ov.active_sessions.length) : '-'"
                :meta="tierLabel"
                :detail="
                    ov
                        ? `${formatNumber(ov.total_guilds)} guilds · ${formatNumber(ov.active_guilds_7d)} active (7d)`
                        : undefined
                "
            />
            <StatCard
                label="Requests (24h)"
                :value="ov ? formatNumber(ov.telemetry.last_24h.requests) : '-'"
                :meta="ov ? `RTF ${ov.telemetry.last_24h.rtf.toFixed(2)}` : undefined"
                :detail="requestsDetail"
            />
            <StatCard
                label="Est. monthly"
                :value="railway.available ? formatUsd(railway.estimated_monthly_usd) : '-'"
                :detail="monthlyDetail"
            />
        </div>

        <div v-if="ov && rt" class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-3">
            <section
                class="rounded-xl border border-neutral-200 bg-white p-5 lg:col-span-2 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="mb-4 flex items-baseline justify-between gap-2">
                    <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                        Runtime
                    </h2>
                    <span class="text-[13px] text-neutral-500 dark:text-neutral-400">
                        {{ rt.residency.single_engine_active ? "Single-engine lock" : "384 MB limit" }}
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
                                    <p class="whitespace-nowrap font-medium text-neutral-950 dark:text-white">
                                        {{ row.name }}
                                    </p>
                                    <p class="mt-0.5 text-[13px] tabular-nums text-neutral-500 sm:hidden dark:text-neutral-400">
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
                title="Audio cache"
                :summary="`${formatBytes(ov.store.audio_cache.total_bytes)} / ${formatBytes(ov.audio_cache_max_bytes)}`"
                :footnote="`${formatNumber(ov.store.audio_cache.total_entries)} / ${formatNumber(ov.store.audio_cache.max_entries)} entries`"
                :segments="cacheSegments"
            />
        </div>

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
            <LineChart
                title="Requests (24h)"
                :labels="chartLabels"
                :series="requestChartSeries"
            />
            <LineChart
                title="Peak memory (24h)"
                :labels="chartLabels"
                :series="rssChartSeries"
                unit="MB"
            />
        </div>

        <section
            v-if="ov"
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Active sessions
                </h2>
                <span class="text-[13px] text-neutral-500 tabular-nums dark:text-neutral-400">
                    {{ formatNumber(ov.active_sessions.length) }}
                </span>
            </div>

            <div
                v-if="ov.active_sessions.length === 0"
                class="py-8 text-center text-[13px] text-neutral-500 dark:text-neutral-400"
            >
                No active voice sessions.
            </div>

            <div v-else class="overflow-x-auto">
                <table class="w-full text-left text-[14px]">
                    <thead>
                        <tr
                            class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                        >
                            <th class="pb-2.5 pr-4 font-medium">Guild</th>
                            <th class="whitespace-nowrap pb-2.5 pr-4 text-right font-medium">
                                Members
                            </th>
                            <th class="hidden whitespace-nowrap pb-2.5 pr-4 text-right font-medium sm:table-cell">
                                Queue
                            </th>
                            <th class="hidden whitespace-nowrap pb-2.5 pr-4 text-right font-medium sm:table-cell">
                                VC chat
                            </th>
                            <th class="whitespace-nowrap pb-2.5 text-right font-medium">
                                Duration
                            </th>
                        </tr>
                    </thead>
                    <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <tr v-for="sess in ov.active_sessions" :key="sess.guild_id">
                            <td class="py-3 pr-4">
                                <div class="flex items-center gap-2.5">
                                    <img
                                        v-if="sess.guild_icon_url"
                                        :src="sess.guild_icon_url"
                                        :alt="sess.guild_name"
                                        class="h-6 w-6 rounded-full object-cover ring-1 ring-neutral-200 dark:ring-neutral-800"
                                    />
                                    <span
                                        class="max-w-44 truncate font-medium text-neutral-950 sm:max-w-56 dark:text-white"
                                        :title="sess.guild_id"
                                    >
                                        {{ sess.guild_name }}
                                    </span>
                                </div>
                            </td>
                            <td class="whitespace-nowrap py-3 pr-4 text-right tabular-nums">
                                {{ sess.member_count }}
                            </td>
                            <td class="hidden whitespace-nowrap py-3 pr-4 text-right tabular-nums sm:table-cell">
                                {{ sess.queue_depth }}
                            </td>
                            <td
                                class="hidden whitespace-nowrap py-3 pr-4 text-right text-[13px] sm:table-cell"
                                :class="
                                    sess.auto_read_vc_chat
                                        ? 'text-neutral-950 dark:text-white'
                                        : 'text-neutral-400 dark:text-neutral-500'
                                "
                            >
                                {{ sess.auto_read_vc_chat ? "On" : "Off" }}
                            </td>
                            <td class="whitespace-nowrap py-3 text-right tabular-nums text-neutral-600 dark:text-neutral-300">
                                {{ formatDurationSeconds(sess.duration_seconds) }}
                            </td>
                        </tr>
                    </tbody>
                </table>
            </div>
        </section>
    </AdminShell>
</template>
