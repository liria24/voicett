<script setup lang="ts">
import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type { RailwayCostSnapshot } from "~~/shared/types/railway";
import type {
    AdminTimeSeriesResponse,
    AdminUptimeResponse,
    UptimeWindow,
} from "~~/shared/types/voicett";
import {
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatRailwayPlan,
    formatTierLabel,
    formatUsd,
} from "~~/shared/utils/format";
import {
    buildContiguousTelemetryGrid,
    buildTelemetryOutcomeSeries,
} from "~~/shared/utils/timeseries-grid";

import type { ChartSeries } from "~/components/LineChart.vue";
import type { StackedBarSeries } from "~/components/StackedBarChart.vue";
import { adminClientCache, useAutoRefreshState } from "~/utils/admin-cache";
import { ADMIN_CACHE_TTLS, ADMIN_DEDUP_KEYS } from "~/utils/admin-resources";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Overview - voicett",
});

const POLL_INTERVAL_MS = 30_000;

interface OverviewInitialPayload {
    overview: OverviewEnvelope | null;
    series: AdminTimeSeriesResponse | null;
    uptime: AdminUptimeResponse | null;
    uptimeWindow: UptimeWindow;
    failedCount: number;
}

const selectedUptimeWindow = ref<UptimeWindow>(adminClientCache.getSelectedUptimeWindow());
const reqFetch = useRequestFetch();
const refreshError = ref<string | null>(null);
let refreshTimer: ReturnType<typeof setInterval> | null = null;
let overviewRevision = 0;

function clearRefreshTimer(): void {
    if (refreshTimer !== null) {
        clearInterval(refreshTimer);
        refreshTimer = null;
    }
}

const { handleAuthFailure, handleFetchError } = useAdminAuth({
    onBeforeRedirect: clearRefreshTimer,
});

const { data: initialData, pending: initialPending } = await useAsyncData<OverviewInitialPayload>(
    "admin-overview-initial",
    async () => {
        const activeWindow = selectedUptimeWindow.value;
        let failedCount = 0;
        const onErr = (err: unknown): null => {
            if (!handleFetchError(err)) {
                failedCount++;
            }
            return null;
        };
        const [ov, ts, up] = await Promise.all([
            adminClientCache.isOverviewFresh(ADMIN_CACHE_TTLS.overview)
                ? Promise.resolve(adminClientCache.getOverview())
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.overview, () =>
                          reqFetch<OverviewEnvelope>("/api/admin/overview"),
                      )
                      .catch(onErr),
            adminClientCache.isSeriesFresh("24h", ADMIN_CACHE_TTLS.overview)
                ? Promise.resolve(adminClientCache.getSeries("24h"))
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.timeseries("24h"), () =>
                          reqFetch<AdminTimeSeriesResponse>("/api/admin/timeseries", {
                              query: { range: "24h" },
                          }),
                      )
                      .catch(onErr),
            adminClientCache.isUptimeFresh(activeWindow, ADMIN_CACHE_TTLS.uptime)
                ? Promise.resolve(adminClientCache.getUptime(activeWindow))
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.uptime(activeWindow), () =>
                          reqFetch<AdminUptimeResponse>("/api/admin/uptime", {
                              query: { window: activeWindow },
                          }),
                      )
                      .catch(onErr),
        ]);
        return {
            overview: ov,
            series: ts,
            uptime: up,
            uptimeWindow: activeWindow,
            failedCount,
        };
    },
    { lazy: true },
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
const cloudflare = shallowRef<CloudflareCostSnapshot | null>(
    adminClientCache.getCloudflareSummary(),
);
const { timeZone, timeZoneLabel } = useAdminTimeZone();

function applyInitialOverviewPayload(payload: OverviewInitialPayload | null | undefined): void {
    if (!payload) {
        return;
    }
    if (overviewRevision === 0) {
        if (payload.overview) {
            envelope.value = payload.overview;
        }
        if (payload.series) {
            series.value = payload.series;
        }
        if (payload.failedCount > 0 && !payload.overview && !envelope.value && import.meta.client) {
            refreshError.value = "Failed to load overview metrics. Try again shortly.";
        }
    }
    if (payload.overview) {
        seedClientCache(
            payload.overview,
            () => adminClientCache.isOverviewFresh(ADMIN_CACHE_TTLS.overview),
            (v) => adminClientCache.setOverview(v),
        );
    }
    if (payload.series) {
        seedClientCache(
            payload.series,
            () => adminClientCache.isSeriesFresh("24h", ADMIN_CACHE_TTLS.overview),
            (v) => adminClientCache.setSeries("24h", v),
        );
    }
    if (payload.uptime) {
        const targetWindow = payload.uptimeWindow;
        if (overviewRevision === 0 && selectedUptimeWindow.value === targetWindow) {
            uptime.value = payload.uptime;
        }
        seedClientCache(
            payload.uptime,
            () => adminClientCache.isUptimeFresh(targetWindow, ADMIN_CACHE_TTLS.uptime),
            (v) => adminClientCache.setUptime(targetWindow, v),
        );
    }
}

applyInitialOverviewPayload(initialData.value);
watch(initialData, (payload) => {
    applyInitialOverviewPayload(payload);
});

const refreshTask = useAbortableTask();
const uptimeTask = useAbortableTask();
const { autoRefresh, setAutoRefresh } = useAutoRefreshState();

let lastPollAt = initialData.value?.overview ? Date.now() : 0;

async function selectUptimeWindow(nextWindow: UptimeWindow, force = false): Promise<void> {
    selectedUptimeWindow.value = nextWindow;
    adminClientCache.setSelectedUptimeWindow(nextWindow);
    const cached = adminClientCache.getUptime(nextWindow);
    uptime.value = cached;

    if (!force && cached && adminClientCache.isUptimeFresh(nextWindow, ADMIN_CACHE_TTLS.uptime)) {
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
    const deferCoreToInitial = !manual && initialPending.value;
    const shouldFetchOverview =
        manual ||
        (!deferCoreToInitial && !adminClientCache.isOverviewFresh(ADMIN_CACHE_TTLS.overview));
    const shouldFetchSeries =
        manual ||
        (!deferCoreToInitial && !adminClientCache.isSeriesFresh("24h", ADMIN_CACHE_TTLS.overview));
    const shouldFetchUptime =
        manual ||
        (!deferCoreToInitial &&
            !adminClientCache.isUptimeFresh(activeWindow, ADMIN_CACHE_TTLS.uptime));
    const shouldFetchRailway =
        manual || !adminClientCache.isRailwaySummaryFresh(ADMIN_CACHE_TTLS.cost);
    const shouldFetchCloudflare =
        manual || !adminClientCache.isCloudflareSummaryFresh(ADMIN_CACHE_TTLS.cost);

    if (
        !shouldFetchOverview &&
        !shouldFetchSeries &&
        !shouldFetchUptime &&
        !shouldFetchRailway &&
        !shouldFetchCloudflare
    ) {
        return;
    }
    const refreshParam = manual ? "&refresh=1" : "";

    await refreshTask.run(async ({ signal, isCurrent }) => {
        if (manual) {
            overviewRevision++;
        }
        refreshError.value = null;
        try {
            const [ovRes, tsRes, upRes, rwRes, cfRes] = await Promise.all([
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
                shouldFetchCloudflare
                    ? fetch(`/api/admin/cloudflare?range=24h&metrics=0${refreshParam}`, { signal })
                    : Promise.resolve(null),
            ]);

            for (const res of [ovRes, tsRes, upRes, rwRes, cfRes]) {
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

            if (cfRes && cfRes.ok) {
                const data = (await cfRes.json()) as CloudflareCostSnapshot;
                if (isCurrent()) {
                    cloudflare.value = data;
                    adminClientCache.setCloudflareSummary(data);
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
    clearRefreshTimer();
});

const ov = computed(() => envelope.value?.overview ?? null);
const rt = computed(() => ov.value?.telemetry.runtime ?? null);
const tierLabel = computed(() => (rt.value ? formatTierLabel(rt.value.residency.tier) : undefined));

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

const monthlyUsd = computed<number | null>(() => {
    const rw = railway.value;
    const cf = cloudflare.value;
    const coreUsd = rw?.available ? rw.estimated_monthly_usd : null;
    const webUsd = cf?.configured && cf.available ? cf.estimated_monthly_usd : null;
    if (coreUsd === null && webUsd === null) {
        return null;
    }
    return (coreUsd ?? 0) + (webUsd ?? 0);
});

const monthlyMeta = computed(() => {
    const coreAvail = Boolean(railway.value?.available);
    const webAvail = Boolean(cloudflare.value?.configured && cloudflare.value.available);
    if (coreAvail && webAvail) {
        return "Core + Web";
    }
    if (webAvail) {
        return "Web";
    }
    return railwayPlanLabel.value;
});

function formatCompactUsd(amount: number): string {
    return Number.isInteger(amount) ? `$${amount}` : formatUsd(amount);
}

const monthlyDetail = computed(() => {
    const rw = railway.value;
    const cf = cloudflare.value;
    if (!rw && !cf) {
        return "Loading...";
    }
    const coreAvail = Boolean(rw?.available);
    const webAvail = Boolean(cf?.configured && cf.available);
    if (!coreAvail && !webAvail) {
        return rw?.configured || cf?.configured ? "Unavailable" : "Not configured";
    }
    if (coreAvail && webAvail) {
        return `Core ${formatCompactUsd(rw!.estimated_monthly_usd)} (${formatUsd(rw!.metered_monthly_usd)} used) · Web ${formatCompactUsd(cf!.estimated_monthly_usd)}`;
    }
    if (coreAvail) {
        const base = `${formatUsd(rw!.metered_monthly_usd)} used · ${formatUsd(rw!.metered_cycle_usd)} cycle`;
        if (rw!.volume) {
            return `${base} · ${Math.round(rw!.volume.current_size_mb)}/${Math.round(rw!.volume.size_mb)} MB`;
        }
        return base;
    }
    return `Web ${cf!.plan === "paid" ? "Paid" : "Free"}`;
});

const grid24h = computed(() => buildContiguousTelemetryGrid(series.value, "24h", timeZone.value));

const requestsChartSubtitle = computed(() => {
    const base = `24h · ${timeZoneLabel.value}`;
    if (!grid24h.value.hasData) {
        return base;
    }
    const total = grid24h.value.slots.reduce((sum, s) => sum + s.requests, 0);
    return total > 0 ? `${base} · ${formatNumber(total)} total` : base;
});

const memoryChartSubtitle = computed(() => {
    const base = `24h · ${timeZoneLabel.value}`;
    if (!grid24h.value.hasData) {
        return base;
    }
    let peak = 0;
    for (const s of grid24h.value.slots) {
        for (const v of [s.peakParentRssMb, s.peakVoicevoxRssMb, s.peakOjtRssMb]) {
            if (typeof v === "number" && v > peak) {
                peak = v;
            }
        }
    }
    return peak > 0 ? `${base} · Peak ${Math.round(peak)} MB` : base;
});

const requestChartSeries = computed<StackedBarSeries[]>(() =>
    buildTelemetryOutcomeSeries(grid24h.value.slots),
);

const rssChartSeries = computed<ChartSeries[]>(() => [
    {
        id: "parent",
        label: "Core",
        color: "var(--chart-1)",
        values: grid24h.value.slots.map((s) => s.peakParentRssMb),
    },
    {
        id: "voicevox",
        label: "VOICEVOX",
        color: "var(--chart-2)",
        values: grid24h.value.slots.map((s) => s.peakVoicevoxRssMb),
    },
    {
        id: "openjtalk",
        label: "Open JTalk",
        color: "var(--chart-3)",
        values: grid24h.value.slots.map((s) => s.peakOjtRssMb),
        dashed: true,
    },
]);

const seriesPending = computed(
    () => (initialPending.value || refreshTask.loading.value) && series.value === null,
);
const uptimePending = computed(
    () =>
        (initialPending.value || refreshTask.loading.value || uptimeTask.loading.value) &&
        uptime.value === null,
);

const banNotice = ref<string | null>(null);
const {
    open: banModalOpen,
    targetType: banTargetType,
    subjectKey: banSubjectKey,
    scope: banScope,
    submitting: banSubmitting,
    error: banError,
    openBanModal,
    submitBan,
} = useAdminBanAction({
    onCreated(res) {
        const suffix =
            res.disconnected_sessions > 0
                ? ` Disconnected ${res.disconnected_sessions} active session(s).`
                : "";
        banNotice.value = `Banned ${res.item.subject_key} (${res.item.scope}).${suffix}`;
        adminClientCache.clearOverview();
        void refreshAll(true);
    },
});
</script>

<template>
    <AdminPanel
        id="overview"
        title="Overview"
        :loading="initialPending || refreshTask.loading.value"
        :last-updated="envelope?.checked_at"
        :show-auto-refresh="true"
        :auto-refresh="autoRefresh"
        @refresh="refreshAll(true)"
        @update:auto-refresh="setAutoRefresh"
    >
        <UAlert
            v-if="envelope && (!envelope.online || !ov)"
            color="error"
            variant="subtle"
            icon="i-ph-warning-circle"
            title="Backend unreachable."
            :description="envelope.error"
            class="mb-6"
        />

        <UAlert
            v-else-if="refreshError"
            color="error"
            variant="subtle"
            icon="i-ph-warning-circle"
            :description="refreshError"
            class="mb-6"
        />

        <UAlert
            v-if="banNotice"
            color="success"
            variant="subtle"
            icon="i-ph-check-circle"
            :description="banNotice"
            class="mb-6"
        />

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
                to="/admin/usage"
                :value="ov ? formatNumber(ov.telemetry.last_24h.requests) : '-'"
                :meta="ov ? `RTF ${ov.telemetry.last_24h.rtf.toFixed(2)}` : undefined"
                :tick-ratio="
                    ov && ov.telemetry.last_24h.requests > 0
                        ? ov.telemetry.last_24h.cache_hit_rate
                        : undefined
                "
                :detail="requestsDetail"
            />
            <StatCard
                label="Monthly bill"
                to="/admin/cost"
                :value="monthlyUsd !== null ? formatUsd(monthlyUsd) : '-'"
                :meta="monthlyMeta"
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

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
            <StackedBarChart
                title="Requests"
                :subtitle="requestsChartSubtitle"
                :labels="grid24h.labels"
                :tooltip-labels="grid24h.tooltipLabels"
                :series="requestChartSeries"
                empty-value-label="No requests"
                :loading="seriesPending"
            />
            <LineChart
                title="Peak memory"
                :subtitle="memoryChartSubtitle"
                :labels="grid24h.labels"
                :tooltip-labels="grid24h.tooltipLabels"
                :series="rssChartSeries"
                unit="MB"
                empty-value-label="Idle (no samples)"
                :loading="seriesPending"
            />
        </div>

        <AdminOverviewRuntimeSection :overview="ov" />

        <AdminOverviewActiveSessionsTable
            :overview="ov"
            @ban-guild="
                openBanModal({ targetType: 'discord_guild', subjectKey: $event, scope: 'all' })
            "
        />

        <AdminSecurityBanModal
            v-model:open="banModalOpen"
            v-model:error="banError"
            :preset-target-type="banTargetType"
            :preset-subject-key="banSubjectKey"
            :preset-scope="banScope"
            :submitting="banSubmitting"
            @submit="submitBan($event)"
        />
    </AdminPanel>
</template>
