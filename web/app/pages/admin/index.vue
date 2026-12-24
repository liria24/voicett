<script setup lang="ts">
import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type { RailwayCostSnapshot } from "~~/shared/types/railway";
import type { AdminSecuritySnapshot } from "~~/shared/types/security";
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
import { buildContiguousTelemetryGrid } from "~~/shared/utils/timeseries-grid";

import type { ChartSeries } from "~/components/LineChart.vue";
import type { StackedBarSeries } from "~/components/StackedBarChart.vue";
import { adminClientCache, useAutoRefreshState } from "~/utils/admin-cache";

definePageMeta({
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
const cloudflare = shallowRef<CloudflareCostSnapshot | null>(
    adminClientCache.getCloudflareSummary(),
);
const securitySummary = shallowRef<AdminSecuritySnapshot | null>(
    initialData.value?.security ?? adminClientCache.getSecuritySummary(),
);
const { timeZone, timeZoneLabel } = useAdminTimeZone();
const { billingMode } = useCostBillingMode();

seedClientCache(
    initialData.value?.overview,
    () => adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS),
    (v) => adminClientCache.setOverview(v),
);
seedClientCache(
    initialData.value?.series,
    () => adminClientCache.isSeriesFresh("24h", OVERVIEW_CACHE_TTL_MS),
    (v) => adminClientCache.setSeries("24h", v),
);
seedClientCache(
    initialData.value?.uptime,
    () => adminClientCache.isUptimeFresh(selectedUptimeWindow.value, UPTIME_CACHE_TTL_MS),
    (v) => adminClientCache.setUptime(selectedUptimeWindow.value, v),
);
seedClientCache(
    initialData.value?.security,
    () => adminClientCache.isSecuritySummaryFresh(SECURITY_POLL_THROTTLE_MS),
    (v) => adminClientCache.setSecuritySummary(v),
);

const refreshTask = useAbortableTask();
const uptimeTask = useAbortableTask();
const refreshError = ref<string | null>(null);
const { autoRefresh, setAutoRefresh } = useAutoRefreshState();

let refreshTimer: ReturnType<typeof setInterval> | null = null;
let lastPollAt = initialData.value?.overview ? Date.now() : 0;

function clearRefreshTimer(): void {
    if (refreshTimer !== null) {
        clearInterval(refreshTimer);
        refreshTimer = null;
    }
}

const { handleAuthFailure } = useAdminAuth({
    onBeforeRedirect: clearRefreshTimer,
});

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
    const shouldFetchSeries =
        manual || !adminClientCache.isSeriesFresh("24h", OVERVIEW_CACHE_TTL_MS);
    const shouldFetchUptime =
        manual || !adminClientCache.isUptimeFresh(activeWindow, UPTIME_CACHE_TTL_MS);
    const shouldFetchRailway =
        manual || !adminClientCache.isRailwaySummaryFresh(RAILWAY_POLL_THROTTLE_MS);
    const shouldFetchCloudflare =
        manual || !adminClientCache.isCloudflareSummaryFresh(RAILWAY_POLL_THROTTLE_MS);
    const shouldFetchSecurity =
        manual || !adminClientCache.isSecuritySummaryFresh(SECURITY_POLL_THROTTLE_MS);

    if (
        !shouldFetchOverview &&
        !shouldFetchSeries &&
        !shouldFetchUptime &&
        !shouldFetchRailway &&
        !shouldFetchCloudflare &&
        !shouldFetchSecurity
    ) {
        return;
    }
    const refreshParam = manual ? "&refresh=1" : "";

    await refreshTask.run(async ({ signal, isCurrent }) => {
        refreshError.value = null;
        try {
            const [ovRes, tsRes, upRes, rwRes, cfRes, secRes] = await Promise.all([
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
                shouldFetchSecurity
                    ? fetch(`/api/admin/security?summary=1&status=active&limit=5${refreshParam}`, {
                          signal,
                      })
                    : Promise.resolve(null),
            ]);

            for (const res of [ovRes, tsRes, upRes, rwRes, cfRes, secRes]) {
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

const monthlyLabel = computed(() =>
    billingMode.value === "billed" ? "Monthly bill" : "Monthly usage",
);

const monthlyUsd = computed<number | null>(() => {
    const rw = railway.value;
    const cf = cloudflare.value;
    const coreUsd = rw?.available
        ? billingMode.value === "billed"
            ? rw.estimated_monthly_usd
            : rw.metered_monthly_usd
        : null;
    const webUsd =
        cf?.configured && cf.available
            ? billingMode.value === "billed"
                ? cf.estimated_monthly_usd
                : cf.overage_monthly_usd
            : null;
    if (coreUsd === null && webUsd === null) {
        return null;
    }
    return (coreUsd ?? 0) + (webUsd ?? 0);
});

const monthlyMeta = computed(() => {
    if (billingMode.value === "usage") {
        return "Usage only";
    }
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
        const coreUsd =
            billingMode.value === "billed" ? rw!.estimated_monthly_usd : rw!.metered_monthly_usd;
        const webUsd =
            billingMode.value === "billed" ? cf!.estimated_monthly_usd : cf!.overage_monthly_usd;
        return `Core ${formatUsd(coreUsd)} · Web ${formatUsd(webUsd)}`;
    }
    if (coreAvail) {
        const base = `${formatUsd(rw!.metered_cycle_usd)} cycle`;
        if (rw!.volume) {
            return `${base} · ${Math.round(rw!.volume.current_size_mb)}/${Math.round(rw!.volume.size_mb)} MB`;
        }
        return base;
    }
    return `Web ${cf!.plan === "paid" ? "Paid" : "Free"}`;
});

const grid24h = computed(() => buildContiguousTelemetryGrid(series.value, "24h", timeZone.value));
const chartSubtitle = computed(() => `24h · ${timeZoneLabel.value}`);

const requestChartSeries = computed<StackedBarSeries[]>(() => [
    {
        id: "cache_hits",
        label: "Cache hit",
        color: "var(--chart-hit)",
        values: grid24h.value.slots.map((s) => s.cacheHits),
    },
    {
        id: "synthesized",
        label: "Synthesized",
        color: "var(--chart-1)",
        values: grid24h.value.slots.map((s) => s.synthesizedRequests),
    },
    {
        id: "errors",
        label: "Errors",
        color: "var(--chart-err)",
        values: grid24h.value.slots.map((s) => s.errors),
    },
]);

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
                to="/admin/usage"
                :value="ov ? formatNumber(ov.telemetry.last_24h.requests) : '-'"
                :meta="ov ? `RTF ${ov.telemetry.last_24h.rtf.toFixed(2)}` : undefined"
                :detail="requestsDetail"
            />
            <StatCard
                :label="monthlyLabel"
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

        <AdminOverviewRuntimeSection :overview="ov" />

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
            <StackedBarChart
                title="Requests"
                :subtitle="chartSubtitle"
                :labels="grid24h.labels"
                :tooltip-labels="grid24h.tooltipLabels"
                :series="requestChartSeries"
                empty-value-label="No requests"
                :loading="seriesPending"
            />
            <LineChart
                title="Peak memory"
                :subtitle="chartSubtitle"
                :labels="grid24h.labels"
                :tooltip-labels="grid24h.tooltipLabels"
                :series="rssChartSeries"
                unit="MB"
                empty-value-label="Idle (no samples)"
                :loading="seriesPending"
            />
        </div>

        <AdminOverviewActiveSessionsTable :overview="ov" />
    </AdminPanel>
</template>
