<script setup lang="ts">
import type { Deferred } from "@void/vue";
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import AdminShell from "../../components/AdminShell.vue";
import BarDistribution, { type DistributionSegment } from "../../components/BarDistribution.vue";
import LineChart, { type ChartSeries } from "../../components/LineChart.vue";
import StatCard from "../../components/StatCard.vue";
import UptimeStrip from "../../components/UptimeStrip.vue";
import type { OverviewEnvelope, OwnerProfile } from "../../types/dashboard";
import type { RailwayCostSnapshot } from "../../types/railway";
import type {
    AdminTimeSeriesResponse,
    AdminUptimeResponse,
    UptimeWindow,
} from "../../types/voicett";
import { adminClientCache, useAutoRefreshState } from "../../utils/admin-cache";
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
    initialOverview: Deferred<OverviewEnvelope>;
    initialSeries: Deferred<AdminTimeSeriesResponse | null>;
    initialUptime: Deferred<AdminUptimeResponse | null>;
    initialRailway: Deferred<RailwayCostSnapshot>;
}>();

const envelope = ref<OverviewEnvelope | null>(
    props.initialOverview.value ?? adminClientCache.overview,
);
const series = ref<AdminTimeSeriesResponse | null>(
    props.initialSeries.value ?? adminClientCache.seriesByRange["24h"] ?? null,
);
const selectedUptimeWindow = ref<UptimeWindow>(adminClientCache.selectedUptimeWindow);
const uptime = ref<AdminUptimeResponse | null>(
    props.initialUptime.value ??
        adminClientCache.uptimeByWindow[selectedUptimeWindow.value] ??
        null,
);
const railway = ref<RailwayCostSnapshot | null>(
    props.initialRailway.value ?? adminClientCache.railwayByRange["24h"] ?? null,
);

const loading = ref(false);
const uptimeLoading = ref(false);
const { autoRefresh, setAutoRefresh } = useAutoRefreshState();

watch(
    () => props.initialOverview.value,
    (val) => {
        if (val) {
            envelope.value = val;
            adminClientCache.overview = val;
        }
    },
    { immediate: true },
);

watch(
    () => props.initialSeries.value,
    (val) => {
        if (val) {
            series.value = val;
            adminClientCache.seriesByRange["24h"] = val;
        }
    },
    { immediate: true },
);

watch(
    () => props.initialUptime.value,
    (val) => {
        if (val) {
            adminClientCache.uptimeByWindow[val.window] = val;
            if (selectedUptimeWindow.value === val.window) {
                uptime.value = val;
            }
        }
    },
    { immediate: true },
);

watch(
    () => props.initialRailway.value,
    (val) => {
        if (val) {
            railway.value = val;
            adminClientCache.railwayByRange["24h"] = val;
        }
    },
    { immediate: true },
);

let refreshTimer: ReturnType<typeof setInterval> | null = null;
let uptimeController: AbortController | null = null;
let uptimeSeq = 0;

async function selectUptimeWindow(nextWindow: UptimeWindow): Promise<void> {
    selectedUptimeWindow.value = nextWindow;
    adminClientCache.selectedUptimeWindow = nextWindow;
    const cached = adminClientCache.uptimeByWindow[nextWindow];
    if (cached) {
        uptime.value = cached;
    } else {
        uptime.value = null;
    }

    uptimeController?.abort();
    const controller = new AbortController();
    uptimeController = controller;
    const seq = ++uptimeSeq;
    uptimeLoading.value = true;
    try {
        const res = await fetch(`/api/admin/uptime?window=${nextWindow}`, {
            signal: controller.signal,
        });
        if (!res.ok || controller.signal.aborted || seq !== uptimeSeq) {
            return;
        }
        const data = (await res.json()) as AdminUptimeResponse;
        if (controller.signal.aborted || seq !== uptimeSeq) {
            return;
        }
        adminClientCache.uptimeByWindow[nextWindow] = data;
        if (selectedUptimeWindow.value === nextWindow) {
            uptime.value = data;
        }
    } catch {
        // Ignore AbortError on rapid window toggles.
    } finally {
        if (seq === uptimeSeq) {
            uptimeLoading.value = false;
        }
    }
}

async function refreshAll(): Promise<void> {
    if (loading.value) {
        return;
    }
    loading.value = true;
    const activeWindow = selectedUptimeWindow.value;
    try {
        const [ovRes, tsRes, upRes, rwRes] = await Promise.all([
            fetch("/api/admin/overview"),
            fetch("/api/admin/timeseries?range=24h"),
            fetch(`/api/admin/uptime?window=${activeWindow}`),
            fetch("/api/admin/railway?range=24h"),
        ]);
        if (ovRes.ok) {
            const data = (await ovRes.json()) as OverviewEnvelope;
            envelope.value = data;
            adminClientCache.overview = data;
        }
        if (tsRes.ok) {
            const data = (await tsRes.json()) as AdminTimeSeriesResponse;
            series.value = data;
            adminClientCache.seriesByRange["24h"] = data;
        }
        if (upRes.ok) {
            const data = (await upRes.json()) as AdminUptimeResponse;
            adminClientCache.uptimeByWindow[activeWindow] = data;
            if (selectedUptimeWindow.value === activeWindow) {
                uptime.value = data;
            }
        }
        if (rwRes.ok) {
            const data = (await rwRes.json()) as RailwayCostSnapshot;
            railway.value = data;
            adminClientCache.railwayByRange["24h"] = data;
        }
    } finally {
        loading.value = false;
    }
}

onMounted(() => {
    if (selectedUptimeWindow.value !== "72h" && !adminClientCache.uptimeByWindow[selectedUptimeWindow.value]) {
        void selectUptimeWindow(selectedUptimeWindow.value);
    }
    refreshTimer = setInterval(() => {
        if (autoRefresh.value) {
            void refreshAll();
        }
    }, 30_000);
});

onBeforeUnmount(() => {
    uptimeController?.abort();
    if (refreshTimer !== null) {
        clearInterval(refreshTimer);
        refreshTimer = null;
    }
});

const ov = computed(() => envelope.value?.overview ?? null);
const rt = computed(() => ov.value?.telemetry.runtime ?? null);
const tierLabel = computed(() =>
    rt.value ? formatTierLabel(rt.value.residency.tier) : undefined,
);

const statusValue = computed(() => {
    if (!envelope.value) {
        return "-";
    }
    if (ov.value?.discord_connected) {
        return "Online";
    }
    if (envelope.value.online) {
        return "Standby";
    }
    return "Offline";
});

const statusDot = computed<"online" | "warn" | "error" | undefined>(() => {
    if (!envelope.value) {
        return undefined;
    }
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
    if (!railway.value) {
        return "Loading...";
    }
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
            active: ov.value.chibi_loaded,
            state: ov.value.chibi_loaded ? "Loaded" : "Idle",
            memory: ov.value.chibi_loaded ? "mmap" : "-",
            detail: `${ov.value.telemetry.current_window.vvm_loads} loads · ${ov.value.telemetry.current_window.vvm_evictions} evictions`,
        },
    ];
});

const seriesPending = computed(() => props.initialSeries.loading && series.value === null);
const uptimePending = computed(
    () => (props.initialUptime.loading || uptimeLoading.value) && uptime.value === null,
);
const overviewPending = computed(() => props.initialOverview.loading && envelope.value === null);
</script>

<template>
    <AdminShell
        :owner="props.owner"
        active-path="/admin"
        title="Overview"
        :loading="loading || overviewPending"
        :show-auto-refresh="true"
        :auto-refresh="autoRefresh"
        :last-updated="formatClockTime(envelope?.checked_at)"
        @refresh="refreshAll"
        @update:auto-refresh="setAutoRefresh"
    >
        <div
            v-if="envelope && (!envelope.online || !ov)"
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
                    ov && envelope
                        ? `${formatDurationSeconds(ov.uptime_seconds)} uptime · ${envelope.latency_ms} ms`
                        : envelope
                          ? `${envelope.latency_ms} ms`
                          : 'Loading...'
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
                :value="railway?.available ? formatUsd(railway.estimated_monthly_usd) : '-'"
                :detail="monthlyDetail"
            />
        </div>

        <div class="mt-6">
            <UptimeStrip
                :uptime="uptime"
                :window="selectedUptimeWindow"
                :loading="uptimePending"
                @update:window="selectUptimeWindow"
            />
        </div>

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-3">
            <section
                class="rounded-xl border border-neutral-200 bg-white p-5 lg:col-span-2 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="mb-4 flex items-baseline justify-between gap-2">
                    <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                        Runtime
                    </h2>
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
                v-if="ov"
                title="Audio cache"
                :summary="`${formatBytes(ov.store.audio_cache.total_bytes)} / ${formatBytes(ov.audio_cache_max_bytes)}`"
                :footnote="`${formatNumber(ov.store.audio_cache.total_entries)} / ${formatNumber(ov.store.audio_cache.max_entries)} entries`"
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
                <div class="h-1.5 w-full animate-pulse rounded-full bg-neutral-100 dark:bg-neutral-900" />
                <div class="mt-4 flex-1 space-y-3">
                    <div class="h-4 w-full animate-pulse rounded bg-neutral-100 dark:bg-neutral-900" />
                    <div class="h-4 w-full animate-pulse rounded bg-neutral-100 dark:bg-neutral-900" />
                    <div class="h-4 w-full animate-pulse rounded bg-neutral-100 dark:bg-neutral-900" />
                </div>
            </section>
        </div>

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
            <LineChart
                title="Requests (24h)"
                :labels="chartLabels"
                :series="requestChartSeries"
                :loading="seriesPending"
            />
            <LineChart
                title="Peak memory (24h)"
                :labels="chartLabels"
                :series="rssChartSeries"
                unit="MB"
                :loading="seriesPending"
            />
        </div>

        <section
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Active sessions
                </h2>
                <span class="text-[13px] text-neutral-500 tabular-nums dark:text-neutral-400">
                    {{ ov ? formatNumber(ov.active_sessions.length) : "-" }}
                </span>
            </div>

            <div
                v-if="!ov"
                class="py-8 text-center text-[13px] text-neutral-500 dark:text-neutral-400"
            >
                Loading...
            </div>

            <div
                v-else-if="ov.active_sessions.length === 0"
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
