<script setup lang="ts">
import type { DistributionSegment } from "~/components/BarDistribution.vue";
import type { ChartSeries } from "~/components/LineChart.vue";
import { adminClientCache, useAutoRefreshState } from "~/utils/admin-cache";
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type { RailwayCostSnapshot } from "~~/shared/types/railway";
import type { AdminSecuritySnapshot } from "~~/shared/types/security";
import type {
    AdminTimeSeriesResponse,
    AdminUptimeResponse,
    UptimeWindow,
} from "~~/shared/types/voicett";
import {
    formatBytes,
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatRailwayPlan,
    formatShortTime,
    formatTierLabel,
    formatUsd,
} from "~~/shared/utils/format";

definePageMeta({
    layout: "admin",
    auth: "user",
});

useHead({
    title: "Overview - voicett",
});

const POLL_INTERVAL_MS = 30_000;
const OVERVIEW_CACHE_TTL_MS = 30_000;
const RAILWAY_POLL_THROTTLE_MS = 120_000;
const SECURITY_POLL_THROTTLE_MS = 60_000;
const UPTIME_CACHE_TTL_MS = 30_000;

interface OverviewInitialPayload {
    overview: OverviewEnvelope | null;
    series: AdminTimeSeriesResponse | null;
    uptime: AdminUptimeResponse | null;
    security: AdminSecuritySnapshot | null;
}

const selectedUptimeWindow = ref<UptimeWindow>(adminClientCache.getSelectedUptimeWindow());
const reqFetch = useRequestFetch();

const { data: initialData } = await useAsyncData<OverviewInitialPayload>(
    "admin-overview-initial",
    async () => {
        const activeWindow = selectedUptimeWindow.value;
        const [ov, ts, up, sec] = await Promise.all([
            adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getOverview())
                : adminClientCache.dedup("overview", () =>
                      reqFetch<OverviewEnvelope>("/api/admin/overview").catch(() => null),
                  ),
            adminClientCache.isSeriesFresh("24h", OVERVIEW_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getSeries("24h"))
                : adminClientCache.dedup("timeseries:24h", () =>
                      reqFetch<AdminTimeSeriesResponse>("/api/admin/timeseries", {
                          query: { range: "24h" },
                      }).catch(() => null),
                  ),
            adminClientCache.isUptimeFresh(activeWindow, UPTIME_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getUptime(activeWindow))
                : adminClientCache.dedup(`uptime:${activeWindow}`, () =>
                      reqFetch<AdminUptimeResponse>("/api/admin/uptime", {
                          query: { window: activeWindow },
                      }).catch(() => null),
                  ),
            adminClientCache.isSecuritySummaryFresh(SECURITY_POLL_THROTTLE_MS)
                ? Promise.resolve(adminClientCache.getSecuritySummary())
                : adminClientCache.dedup("security:summary", () =>
                      reqFetch<AdminSecuritySnapshot>("/api/admin/security", {
                          query: { summary: "1", status: "active", limit: "5" },
                      }).catch(() => null),
                  ),
        ]);
        return { overview: ov, series: ts, uptime: up, security: sec };
    },
);

const envelope = shallowRef<OverviewEnvelope | null>(
    initialData.value?.overview ?? adminClientCache.getOverview(),
);
const series = shallowRef<AdminTimeSeriesResponse | null>(
    initialData.value?.series ?? adminClientCache.getSeries("24h"),
);
const uptime = shallowRef<AdminUptimeResponse | null>(
    initialData.value?.uptime ?? adminClientCache.getUptime(selectedUptimeWindow.value),
);
const railway = shallowRef<RailwayCostSnapshot | null>(adminClientCache.getRailwaySummary());
const securitySummary = shallowRef<AdminSecuritySnapshot | null>(
    initialData.value?.security ?? adminClientCache.getSecuritySummary(),
);

if (import.meta.client) {
    if (initialData.value?.overview && !adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS)) {
        adminClientCache.setOverview(initialData.value.overview);
    }
    if (initialData.value?.series && !adminClientCache.isSeriesFresh("24h", OVERVIEW_CACHE_TTL_MS)) {
        adminClientCache.setSeries("24h", initialData.value.series);
    }
    if (
        initialData.value?.uptime &&
        !adminClientCache.isUptimeFresh(selectedUptimeWindow.value, UPTIME_CACHE_TTL_MS)
    ) {
        adminClientCache.setUptime(selectedUptimeWindow.value, initialData.value.uptime);
    }
    if (
        initialData.value?.security &&
        !adminClientCache.isSecuritySummaryFresh(SECURITY_POLL_THROTTLE_MS)
    ) {
        adminClientCache.setSecuritySummary(initialData.value.security);
    }
}

const refreshTask = useAbortableTask();
const uptimeTask = useAbortableTask();
const refreshError = ref<string | null>(null);
const { autoRefresh, setAutoRefresh } = useAutoRefreshState();

let refreshTimer: ReturnType<typeof setInterval> | null = null;
let lastPollAt = initialData.value?.overview ? Date.now() : 0;

function handleAuthFailure(res: Response): boolean {
    if (res.status === 401 || res.status === 403) {
        if (refreshTimer !== null) {
            clearInterval(refreshTimer);
            refreshTimer = null;
        }
        window.location.href = "/login";
        return true;
    }
    return false;
}

async function selectUptimeWindow(nextWindow: UptimeWindow, force = false): Promise<void> {
    selectedUptimeWindow.value = nextWindow;
    adminClientCache.setSelectedUptimeWindow(nextWindow);
    const cached = adminClientCache.getUptime(nextWindow);
    uptime.value = cached;

    if (!force && cached && adminClientCache.isUptimeFresh(nextWindow, UPTIME_CACHE_TTL_MS)) {
        uptimeTask.abort();
        return;
    }

    await uptimeTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch(
                `/api/admin/uptime?window=${nextWindow}${force ? "&refresh=1" : ""}`,
                { signal },
            );
            if (handleAuthFailure(res) || !res.ok || !isCurrent()) {
                return;
            }
            const data = (await res.json()) as AdminUptimeResponse;
            if (!isCurrent()) {
                return;
            }
            adminClientCache.setUptime(nextWindow, data);
            if (selectedUptimeWindow.value === nextWindow) {
                uptime.value = data;
            }
        } catch {
            // Ignore aborted window toggles.
        }
    });
}

async function refreshAll(manual = false): Promise<void> {
    if (!manual && typeof document !== "undefined" && document.hidden) {
        return;
    }
    const activeWindow = selectedUptimeWindow.value;
    const shouldFetchOverview = manual || !adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS);
    const shouldFetchSeries = manual || !adminClientCache.isSeriesFresh("24h", OVERVIEW_CACHE_TTL_MS);
    const shouldFetchUptime =
        manual || !adminClientCache.isUptimeFresh(activeWindow, UPTIME_CACHE_TTL_MS);
    const shouldFetchRailway =
        manual || !adminClientCache.isRailwaySummaryFresh(RAILWAY_POLL_THROTTLE_MS);
    const shouldFetchSecurity =
        manual || !adminClientCache.isSecuritySummaryFresh(SECURITY_POLL_THROTTLE_MS);

    if (
        !shouldFetchOverview &&
        !shouldFetchSeries &&
        !shouldFetchUptime &&
        !shouldFetchRailway &&
        !shouldFetchSecurity
    ) {
        return;
    }
    const refreshParam = manual ? "&refresh=1" : "";

    await refreshTask.run(async ({ signal, isCurrent }) => {
        refreshError.value = null;
        try {
            const [ovRes, tsRes, upRes, rwRes, secRes] = await Promise.all([
                shouldFetchOverview
                    ? fetch(`/api/admin/overview${manual ? "?refresh=1" : ""}`, { signal })
                    : Promise.resolve(null),
                shouldFetchSeries
                    ? fetch(`/api/admin/timeseries?range=24h${refreshParam}`, { signal })
                    : Promise.resolve(null),
                shouldFetchUptime
                    ? fetch(`/api/admin/uptime?window=${activeWindow}${refreshParam}`, { signal })
                    : Promise.resolve(null),
                shouldFetchRailway
                    ? fetch(`/api/admin/railway?range=24h&metrics=0${refreshParam}`, { signal })
                    : Promise.resolve(null),
                shouldFetchSecurity
                    ? fetch(
                          `/api/admin/security?summary=1&status=active&limit=5${refreshParam}`,
                          { signal },
                      )
                    : Promise.resolve(null),
            ]);

            for (const res of [ovRes, tsRes, upRes, rwRes, secRes]) {
                if (res && handleAuthFailure(res)) {
                    return;
                }
            }
            if (!isCurrent()) {
                return;
            }

            let failedCount = 0;
            if (ovRes) {
                if (ovRes.ok) {
                    const data = (await ovRes.json()) as OverviewEnvelope;
                    if (isCurrent()) {
                        envelope.value = data;
                        adminClientCache.setOverview(data);
                    }
                } else {
                    failedCount++;
                }
            }

            if (tsRes) {
                if (tsRes.ok) {
                    const data = (await tsRes.json()) as AdminTimeSeriesResponse;
                    if (isCurrent()) {
                        series.value = data;
                        adminClientCache.setSeries("24h", data);
                    }
                } else {
                    failedCount++;
                }
            }

            if (upRes) {
                if (upRes.ok) {
                    const data = (await upRes.json()) as AdminUptimeResponse;
                    if (isCurrent()) {
                        adminClientCache.setUptime(activeWindow, data);
                        if (selectedUptimeWindow.value === activeWindow) {
                            uptime.value = data;
                        }
                    }
                } else {
                    failedCount++;
                }
            }

            if (rwRes && rwRes.ok) {
                const data = (await rwRes.json()) as RailwayCostSnapshot;
                if (isCurrent()) {
                    railway.value = data;
                    // Store only in the summary slot so `metrics=0` never overwrites
                    // `/admin/cost`'s `24h` chart freshness timestamp.
                    adminClientCache.setRailwaySummary(data);
                }
            }

            if (secRes && secRes.ok) {
                const data = (await secRes.json()) as AdminSecuritySnapshot;
                if (isCurrent()) {
                    securitySummary.value = data;
                    adminClientCache.setSecuritySummary(data);
                }
            }

            lastPollAt = Date.now();
            if (manual && failedCount > 0) {
                refreshError.value = "Some metrics failed to refresh. Try again shortly.";
            }
        } catch {
            if (manual && isCurrent()) {
                refreshError.value = "Failed to refresh metrics. Check your connection.";
            }
        }
    });
}

function onVisibilityChange(): void {
    if (!document.hidden && autoRefresh.value && Date.now() - lastPollAt >= POLL_INTERVAL_MS) {
        void refreshAll(false);
    }
}

onMounted(() => {
    // Only fetches endpoints not already freshly hydrated by SSR or recent tab navigation
    // (such as non-blocking Railway summary).
    void refreshAll(false);
    document.addEventListener("visibilitychange", onVisibilityChange);
    refreshTimer = setInterval(() => {
        if (autoRefresh.value && !document.hidden) {
            void refreshAll(false);
        }
    }, POLL_INTERVAL_MS);
});

onBeforeUnmount(() => {
    if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onVisibilityChange);
    }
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

const railwayPlanLabel = computed(() => formatRailwayPlan(railway.value?.billing?.plan));

const monthlyDetail = computed(() => {
    if (!railway.value) {
        return "Loading...";
    }
    if (!railway.value.available) {
        return railway.value.configured ? "Unavailable" : "Not configured";
    }
    const base = `${formatUsd(railway.value.current_cycle_usd)} cycle`;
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

const openSecurityHighPlus = computed(
    () =>
        (securitySummary.value?.counts.open_critical ?? 0) +
        (securitySummary.value?.counts.open_high ?? 0),
);
const overviewPending = computed(() => refreshTask.loading.value && envelope.value === null);
const seriesPending = computed(() => refreshTask.loading.value && series.value === null);
const uptimePending = computed(
    () => (refreshTask.loading.value || uptimeTask.loading.value) && uptime.value === null,
);
</script>

<template>
    <AdminPanel
        id="overview"
        title="Overview"
        :loading="refreshTask.loading.value || overviewPending"
        :show-auto-refresh="true"
        :auto-refresh="autoRefresh"
        @refresh="refreshAll(true)"
        @update:auto-refresh="setAutoRefresh"
    >
        <UAlert
            v-if="envelope && (!envelope.online || !ov)"
            color="error"
            variant="subtle"
            title="Backend unreachable."
            :description="envelope.error"
            class="mb-6"
        />

        <UAlert
            v-else-if="refreshError"
            color="error"
            variant="subtle"
            :description="refreshError"
            class="mb-6"
        />

        <UAlert
            v-if="openSecurityHighPlus > 0"
            color="warning"
            variant="subtle"
            icon="i-ph-shield-warning"
            :title="`${openSecurityHighPlus} open critical/high security incident${openSecurityHighPlus > 1 ? 's' : ''}`"
            :description="
                securitySummary?.incidents[0]?.title ??
                'Review active security incidents and audit events.'
            "
            class="mb-6"
        >
            <template #actions>
                <UButton
                    to="/admin/security"
                    color="neutral"
                    variant="outline"
                    size="xs"
                    label="Review incidents"
                />
            </template>
        </UAlert>

        <StatGrid :cols="4">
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
                :meta="railwayPlanLabel"
                :detail="monthlyDetail"
            />
        </StatGrid>

        <div class="mt-6">
            <UptimeStrip
                :uptime="uptime"
                :window="selectedUptimeWindow"
                :loading="uptimePending"
                @update:window="selectUptimeWindow($event)"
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
                <USkeleton class="h-1.5 w-full rounded-full" />
                <div class="mt-4 flex-1 space-y-3">
                    <USkeleton class="h-4 w-full rounded" />
                    <USkeleton class="h-4 w-full rounded" />
                    <USkeleton class="h-4 w-full rounded" />
                </div>
            </section>
        </div>

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
            <LineChart
                title="Requests (24h)"
                subtitle="UTC"
                :labels="chartLabels"
                :series="requestChartSeries"
                :loading="seriesPending"
            />
            <LineChart
                title="Peak memory (24h)"
                subtitle="UTC"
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

            <div v-if="!ov" class="space-y-2.5 py-2" aria-hidden="true">
                <USkeleton class="h-8 w-full rounded" />
                <USkeleton class="h-8 w-full rounded" />
            </div>

            <UEmpty
                v-else-if="ov.active_sessions.length === 0"
                variant="naked"
                description="No active voice sessions."
                :ui="{
                    root: 'py-8',
                    description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                }"
            />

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
                            <th
                                class="hidden whitespace-nowrap pb-2.5 pr-4 text-right font-medium sm:table-cell"
                            >
                                Queue
                            </th>
                            <th
                                class="hidden whitespace-nowrap pb-2.5 pr-4 text-right font-medium sm:table-cell"
                            >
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
                                    <UAvatar
                                        :src="sess.guild_icon_url"
                                        :alt="sess.guild_name"
                                        size="xs"
                                        loading="lazy"
                                        decoding="async"
                                        class="ring-1 ring-neutral-200 dark:ring-neutral-800"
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
                            <td
                                class="hidden whitespace-nowrap py-3 pr-4 text-right tabular-nums sm:table-cell"
                            >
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
                            <td
                                class="whitespace-nowrap py-3 text-right tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                {{ formatDurationSeconds(sess.duration_seconds) }}
                            </td>
                        </tr>
                    </tbody>
                </table>
            </div>
        </section>
    </AdminPanel>
</template>
