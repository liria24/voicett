<script setup lang="ts">
import type { CloudflareCostSnapshot } from "~~/shared/types/cloudflare";
import type {
    ChartReferenceLine,
    ChartTooltipNote,
    OverviewEnvelope,
    SegmentedOption,
} from "~~/shared/types/dashboard";
import type { RailwayCostSnapshot } from "~~/shared/types/railway";
import type {
    AdminDailyActivityResponse,
    AdminTimeSeriesResponse,
    AdminUptimeResponse,
    TimeRange,
    UptimeWindow,
} from "~~/shared/types/voicett";
import { computeUsageRangeSummary } from "~~/shared/utils/chart-insights";
import { computeBurnPaceSummary, computeCoreCostDrivers } from "~~/shared/utils/cost-summary";
import {
    formatBytes,
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatRailwayPlan,
    formatUsd,
} from "~~/shared/utils/format";
import { buildPrewarmSummary } from "~~/shared/utils/prewarm-summary";
import {
    buildContiguousTelemetryGrid,
    buildTelemetryOutcomeSeries,
} from "~~/shared/utils/timeseries-grid";

import type { InlineSwitchOption } from "~/components/InlineSwitch.vue";
import type { ChartSeries } from "~/components/LineChart.vue";
import type { StackedBarSeries } from "~/components/StackedBarChart.vue";
import { adminClientCache, useAutoRefreshState } from "~/utils/admin-cache";
import { ADMIN_CACHE_TTLS, ADMIN_DEDUP_KEYS, ADMIN_ENDPOINTS } from "~/utils/admin-resources";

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
    activity: AdminDailyActivityResponse | null;
    uptimeWindow: UptimeWindow;
    range: TimeRange;
    failedCount: number;
}

const rangeOptions: readonly SegmentedOption<TimeRange>[] = [
    { value: "24h", label: "24h" },
    { value: "7d", label: "7d" },
    { value: "30d", label: "30d" },
];

const requestsModeOptions: readonly InlineSwitchOption<"engine" | "outcome">[] = [
    { value: "engine", label: "Engine" },
    { value: "outcome", label: "Outcome" },
];

const selectedRange = ref<TimeRange>("7d");
const requestsChartMode = ref<"engine" | "outcome">("engine");
const selectedUptimeWindow = ref<UptimeWindow>(adminClientCache.getSelectedUptimeWindow());
const reqFetch = useRequestFetch();
const refreshError = ref<string | null>(null);
const { syncDailyBurnUsd } = useAdminNavBadges();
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

function syncRailwayBurnBadge(snap: RailwayCostSnapshot | null): void {
    const burn = computeBurnPaceSummary(snap);
    if (burn) {
        syncDailyBurnUsd(burn.daily7dUsd);
    }
}

const { data: initialData, pending: initialPending } = await useAsyncData<OverviewInitialPayload>(
    "admin-overview-initial",
    async () => {
        const activeWindow = selectedUptimeWindow.value;
        const activeRange = selectedRange.value;
        let failedCount = 0;
        const onErr = (err: unknown): null => {
            if (!handleFetchError(err)) {
                failedCount++;
            }
            return null;
        };
        const [ov, ts, up, act] = await Promise.all([
            adminClientCache.isOverviewFresh(ADMIN_CACHE_TTLS.overview)
                ? Promise.resolve(adminClientCache.getOverview())
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.overview, () =>
                          reqFetch<OverviewEnvelope>("/api/admin/overview"),
                      )
                      .catch(onErr),
            adminClientCache.isSeriesFresh(activeRange, ADMIN_CACHE_TTLS.range)
                ? Promise.resolve(adminClientCache.getSeries(activeRange))
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.timeseries(activeRange), () =>
                          reqFetch<AdminTimeSeriesResponse>("/api/admin/timeseries", {
                              query: { range: activeRange },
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
            adminClientCache.isDailyActivityFresh(ADMIN_CACHE_TTLS.activity)
                ? Promise.resolve(adminClientCache.getDailyActivity())
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.activity(), () =>
                          reqFetch<AdminDailyActivityResponse>("/api/admin/activity", {
                              query: { days: 365 },
                          }),
                      )
                      .catch(onErr),
        ]);
        return {
            overview: ov,
            series: ts,
            uptime: up,
            activity: act,
            uptimeWindow: activeWindow,
            range: activeRange,
            failedCount,
        };
    },
    { lazy: true },
);

const envelope = shallowRef<OverviewEnvelope | null>(
    initialData.value?.overview ?? adminClientCache.getOverview(),
);
const series = shallowRef<AdminTimeSeriesResponse | null>(
    initialData.value?.series ?? adminClientCache.getSeries(selectedRange.value),
);
const uptime = shallowRef<AdminUptimeResponse | null>(
    initialData.value?.uptime ?? adminClientCache.getUptime(selectedUptimeWindow.value),
);
const activity = shallowRef<AdminDailyActivityResponse | null>(
    initialData.value?.activity ?? adminClientCache.getDailyActivity(),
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
        if (payload.series && selectedRange.value === payload.range) {
            series.value = payload.series;
        }
        if (payload.activity) {
            activity.value = payload.activity;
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
            () => adminClientCache.isSeriesFresh(payload.range, ADMIN_CACHE_TTLS.range),
            (v) => adminClientCache.setSeries(payload.range, v),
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
    if (payload.activity) {
        seedClientCache(
            payload.activity,
            () => adminClientCache.isDailyActivityFresh(ADMIN_CACHE_TTLS.activity),
            (v) => adminClientCache.setDailyActivity(v),
        );
    }
}

applyInitialOverviewPayload(initialData.value);
watch(initialData, (payload) => {
    applyInitialOverviewPayload(payload);
});

const refreshTask = useAbortableTask();
const rangeTask = useAbortableTask();
const uptimeTask = useAbortableTask();
const { autoRefresh, setAutoRefresh } = useAutoRefreshState();

let lastPollAt = initialData.value?.overview ? Date.now() : 0;

async function selectRange(nextRange: TimeRange): Promise<void> {
    if (nextRange === selectedRange.value) {
        return;
    }
    overviewRevision++;
    selectedRange.value = nextRange;
    refreshError.value = null;
    const cached = adminClientCache.getSeries(nextRange);
    series.value = cached;
    if (cached && adminClientCache.isSeriesFresh(nextRange, ADMIN_CACHE_TTLS.range)) {
        rangeTask.abort();
        return;
    }
    await rangeTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch(ADMIN_ENDPOINTS.timeseries(nextRange, false), { signal });
            if (handleAuthFailure(res) || !res.ok || !isCurrent()) {
                return;
            }
            const data = (await res.json()) as AdminTimeSeriesResponse;
            if (!isCurrent()) {
                return;
            }
            adminClientCache.setSeries(nextRange, data);
            if (selectedRange.value === nextRange) {
                series.value = data;
            }
        } catch {
            // Ignore aborted range switches.
        }
    });
}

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
    const activeRange = selectedRange.value;
    const deferCoreToInitial = !manual && initialPending.value;
    const shouldFetchOverview =
        manual ||
        (!deferCoreToInitial && !adminClientCache.isOverviewFresh(ADMIN_CACHE_TTLS.overview));
    const shouldFetchSeries =
        manual ||
        (!deferCoreToInitial &&
            !adminClientCache.isSeriesFresh(activeRange, ADMIN_CACHE_TTLS.range));
    const shouldFetchUptime =
        manual ||
        (!deferCoreToInitial &&
            !adminClientCache.isUptimeFresh(activeWindow, ADMIN_CACHE_TTLS.uptime));
    const shouldFetchActivity =
        manual ||
        (!deferCoreToInitial && !adminClientCache.isDailyActivityFresh(ADMIN_CACHE_TTLS.activity));
    const shouldFetchRailway =
        manual || !adminClientCache.isRailwaySummaryFresh(ADMIN_CACHE_TTLS.cost);
    const shouldFetchCloudflare =
        manual || !adminClientCache.isCloudflareSummaryFresh(ADMIN_CACHE_TTLS.cost);

    if (
        !shouldFetchOverview &&
        !shouldFetchSeries &&
        !shouldFetchUptime &&
        !shouldFetchActivity &&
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
            const [ovRes, tsRes, upRes, actRes, rwRes, cfRes] = await Promise.all([
                shouldFetchOverview
                    ? fetch(`/api/admin/overview${manual ? "?refresh=1" : ""}`, { signal })
                    : Promise.resolve(null),
                shouldFetchSeries
                    ? fetch(ADMIN_ENDPOINTS.timeseries(activeRange, manual), { signal })
                    : Promise.resolve(null),
                shouldFetchUptime
                    ? fetch(`/api/admin/uptime?window=${activeWindow}${refreshParam}`, { signal })
                    : Promise.resolve(null),
                shouldFetchActivity
                    ? fetch(ADMIN_ENDPOINTS.activity(365, manual), { signal })
                    : Promise.resolve(null),
                shouldFetchRailway
                    ? fetch(`/api/admin/railway?range=24h&metrics=0${refreshParam}`, { signal })
                    : Promise.resolve(null),
                shouldFetchCloudflare
                    ? fetch(`/api/admin/cloudflare?range=24h&metrics=0${refreshParam}`, { signal })
                    : Promise.resolve(null),
            ]);

            for (const res of [ovRes, tsRes, upRes, actRes, rwRes, cfRes]) {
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
                        adminClientCache.setSeries(activeRange, data);
                        if (selectedRange.value === activeRange) {
                            series.value = data;
                        }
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

            if (actRes?.ok) {
                const data = (await actRes.json()) as AdminDailyActivityResponse;
                if (isCurrent()) {
                    activity.value = data;
                    adminClientCache.setDailyActivity(data);
                }
            }

            if (rwRes?.ok) {
                const data = (await rwRes.json()) as RailwayCostSnapshot;
                if (isCurrent()) {
                    railway.value = data;
                    adminClientCache.setRailwaySummary(data);
                    syncRailwayBurnBadge(data);
                }
            }

            if (cfRes?.ok) {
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
    syncRailwayBurnBadge(railway.value);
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

const telemetryGrid = computed(() =>
    buildContiguousTelemetryGrid(series.value, selectedRange.value, timeZone.value),
);

const usageSummary = computed(() =>
    computeUsageRangeSummary(telemetryGrid.value, selectedRange.value),
);

const discordStatusMeta = computed(() => {
    if (!envelope.value) {
        return undefined;
    }
    if (ov.value?.discord_connected) {
        return `Online · ${envelope.value.latency_ms}ms`;
    }
    if (envelope.value.online) {
        return `Standby · ${envelope.value.latency_ms}ms`;
    }
    return "Offline";
});

const discordStatusTone = computed<"ok" | "warn" | "error" | "default">(() => {
    if (!envelope.value) {
        return "default";
    }
    if (ov.value?.discord_connected) {
        return "ok";
    }
    if (envelope.value.online) {
        return "warn";
    }
    return "error";
});

const discordDot = computed<"online" | "warn" | "error" | undefined>(() => {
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

const discordDetail = computed(() => {
    if (!ov.value) {
        return "Loading...";
    }
    const parts: string[] = [];
    if (usageSummary.value.peakActiveVcs > 0) {
        parts.push(`Peak ${formatNumber(usageSummary.value.peakActiveVcs)}`);
    }
    parts.push(
        `${formatNumber(ov.value.total_guilds)} guilds`,
        `${formatDurationSeconds(ov.value.uptime_seconds)} up`,
    );
    return parts.join(" · ");
});

const liveSessionCount = computed(() => ov.value?.active_live_sessions ?? 0);
const liveDot = computed<"online" | "idle" | undefined>(() => {
    if (!ov.value) {
        return undefined;
    }
    return liveSessionCount.value > 0 ? "online" : "idle";
});

const requestsKpiValue = computed(() => {
    if (telemetryGrid.value.hasData) {
        return formatNumber(usageSummary.value.totalRequests);
    }
    if (ov.value) {
        const win =
            selectedRange.value === "24h"
                ? ov.value.telemetry.last_24h
                : ov.value.telemetry.last_7d;
        return formatNumber(win.requests);
    }
    return "-";
});

const requestsKpiDetail = computed(() => {
    if (telemetryGrid.value.hasData) {
        const s = usageSummary.value;
        const parts: string[] = [];
        if (s.peakRequests > 0) {
            parts.push(`Peak ${formatNumber(s.peakRequests)}${s.slotUnitSuffix}`);
        }
        if (s.peakP95Ms !== null) {
            parts.push(`P95 ${formatNumber(s.peakP95Ms)}ms`);
        }
        if (s.errors > 0) {
            parts.push(`${formatNumber(s.errors)} err`);
        }
        return parts.join(" · ") || `${formatPercent(s.cacheHitRate)} cache`;
    }
    if (ov.value) {
        const last24 = ov.value.telemetry.last_24h;
        return `${formatPercent(last24.cache_hit_rate)} cache · ${last24.p95_ms}ms p95`;
    }
    return "Loading...";
});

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

const includedCreditUsd = computed(() => {
    const raw = railway.value?.billing?.included_credit_usd;
    return typeof raw === "number" && raw > 0 ? raw : 0;
});

const monthlyMeta = computed(() => {
    const rw = railway.value;
    if (rw?.available && includedCreditUsd.value > 0) {
        const creditStr = Number.isInteger(includedCreditUsd.value)
            ? `$${includedCreditUsd.value}`
            : formatUsd(includedCreditUsd.value);
        return `${formatUsd(rw.metered_monthly_usd)} / ${creditStr}`;
    }
    return formatRailwayPlan(rw?.billing?.plan);
});

const coreCostDrivers = computed(() => computeCoreCostDrivers(railway.value?.breakdown ?? []));

const creditBarSegments = computed(() => {
    const rw = railway.value;
    const credit = includedCreditUsd.value;
    if (!rw?.available || credit <= 0 || coreCostDrivers.value.drivers.length === 0) {
        return [];
    }
    const totalUsed = Math.max(0, rw.metered_monthly_usd);
    const scaleRatio = Math.min(1, totalUsed / credit);
    return coreCostDrivers.value.drivers
        .filter((d) => d.estimatedUsd > 0)
        .map((d) => ({
            id: d.measurement,
            label: d.label,
            color: d.color,
            widthPct: Math.max(0.5, d.shareRatio * scaleRatio * 100),
            tooltip: `${d.label}: ${formatUsd(d.estimatedUsd)} (${d.shareLabel} of metered)`,
        }));
});

const monthlyFallbackDetail = computed(() => {
    const rw = railway.value;
    const cf = cloudflare.value;
    if (!rw && !cf) {
        return "Loading...";
    }
    if (!rw?.available && !(cf?.configured && cf.available)) {
        return rw?.configured || cf?.configured ? "Unavailable" : "Not configured";
    }
    return `${formatUsd(rw?.metered_monthly_usd ?? 0)} metered`;
});

const chartRangeLabel = computed(() => `${selectedRange.value} · ${timeZoneLabel.value}`);

const requestsChartSeries = computed<StackedBarSeries[]>(() => {
    if (requestsChartMode.value === "outcome") {
        return buildTelemetryOutcomeSeries(telemetryGrid.value.slots);
    }
    return [
        {
            id: "voicevox",
            label: "VOICEVOX",
            color: "var(--chart-1)",
            values: telemetryGrid.value.slots.map((s) => s.voicevoxRequests),
        },
        {
            id: "chibi",
            label: "Chibi-TTS",
            color: "var(--chart-2)",
            values: telemetryGrid.value.slots.map((s) => s.chibiRequests),
        },
        {
            id: "openjtalk",
            label: "Open JTalk",
            color: "var(--chart-3)",
            values: telemetryGrid.value.slots.map((s) => s.openjtalkRequests),
        },
    ];
});

const requestsErrorCounts = computed<readonly number[] | undefined>(() =>
    requestsChartMode.value === "engine"
        ? telemetryGrid.value.slots.map((s) => s.errors)
        : undefined,
);

const requestsTooltipFootnotes = computed<readonly (readonly ChartTooltipNote[] | null)[]>(() =>
    telemetryGrid.value.slots.map((slot) => {
        if (slot.requests <= 0) {
            return null;
        }
        const notes: ChartTooltipNote[] = [];
        if (requestsChartMode.value === "engine") {
            notes.push({
                label: "Cache",
                value: formatPercent(slot.cacheHits / slot.requests, 0),
            });
        }
        if (slot.peakActiveVcs > 0) {
            notes.push({
                value: `${slot.peakActiveVcs} ${slot.peakActiveVcs === 1 ? "VC" : "VCs"}`,
            });
        }
        if (requestsChartMode.value === "engine" && slot.errors > 0) {
            notes.push({ value: `${formatNumber(slot.errors)} err`, tone: "error" });
        }
        return notes.length > 0 ? notes : null;
    }),
);

const latencySeries = computed<ChartSeries[]>(() => [
    {
        id: "p95",
        label: "P95",
        color: "var(--chart-1)",
        values: telemetryGrid.value.slots.map((s) => s.p95Ms),
    },
    {
        id: "p50",
        label: "P50",
        color: "var(--chart-2)",
        values: telemetryGrid.value.slots.map((s) => s.p50Ms),
        dashed: true,
    },
]);

const latencySubtitle = computed(() => {
    const p50 = usageSummary.value.weightedP50Ms;
    return p50 !== null ? `P50 ${formatNumber(p50)}ms` : chartRangeLabel.value;
});

const latencyRtfLabel = computed(() => {
    const rtf = usageSummary.value.weightedRtf;
    return rtf !== null ? `RTF ${rtf.toFixed(2)}x` : null;
});

const latencyReferenceLines = computed<ChartReferenceLine[]>(() => {
    const p50 = usageSummary.value.weightedP50Ms;
    if (p50 === null || p50 <= 0) {
        return [];
    }
    return [
        {
            id: "avg-p50",
            value: p50,
            label: `avg P50 ${formatNumber(p50)}ms`,
            color: "var(--chart-2)",
        },
    ];
});

const latencyTooltipFootnotes = computed<readonly (readonly ChartTooltipNote[] | null)[]>(() =>
    telemetryGrid.value.slots.map((slot) => {
        if (slot.p50Ms === null && slot.p95Ms === null) {
            return null;
        }
        const parts: string[] = [];
        if (slot.synthesizedRequests > 0) {
            parts.push(`${formatNumber(slot.synthesizedRequests)} synth`);
        }
        if (slot.rtf !== null && slot.rtf > 0) {
            parts.push(`RTF ${slot.rtf.toFixed(2)}x`);
        }
        return parts.length > 0 ? [{ value: parts.join(" · ") }] : null;
    }),
);

// Row 4 Left: Integrated Audio cache hit-rate % trend + storage allocation bar
const cacheHitSeries = computed<ChartSeries[]>(() => [
    {
        id: "cache_hit_rate",
        label: "Hit rate (%)",
        color: "var(--chart-hit)",
        values: telemetryGrid.value.slots.map((slot) =>
            slot.requests > 0 ? Math.round((slot.cacheHits / slot.requests) * 1000) / 10 : null,
        ),
    },
]);

const cacheHitTooltipFootnotes = computed<readonly (readonly ChartTooltipNote[] | null)[]>(() =>
    telemetryGrid.value.slots.map((slot) => {
        if (slot.requests <= 0) {
            return null;
        }
        return [
            { label: "Cache hits", value: formatNumber(slot.cacheHits) },
            { label: "Synthesized", value: formatNumber(slot.synthesizedRequests) },
        ];
    }),
);

const cacheHitSubtitle = computed(() => {
    if (telemetryGrid.value.hasData && usageSummary.value.totalRequests > 0) {
        return `${formatPercent(usageSummary.value.cacheHitRate)} hit`;
    }
    if (ov.value && ov.value.telemetry.last_24h.requests > 0) {
        return `${formatPercent(ov.value.telemetry.last_24h.cache_hit_rate)} hit (24h)`;
    }
    return selectedRange.value;
});

const audioCacheStorage = computed(() => {
    const cur = ov.value;
    if (!cur) {
        return null;
    }
    const cache = cur.store.audio_cache;
    const maxBytes = cur.audio_cache_max_bytes > 0 ? cur.audio_cache_max_bytes : 256 * 1024 * 1024;
    const usedPct = Math.min(100, Math.max(0, Math.round((cache.total_bytes / maxBytes) * 100)));
    const mainPct = Math.min(100, (cache.main_bytes / maxBytes) * 100);
    const windowPct = Math.min(Math.max(0, 100 - mainPct), (cache.window_bytes / maxBytes) * 100);
    const freeBytes = Math.max(0, maxBytes - cache.total_bytes);
    return {
        ratioHeader: `${formatBytes(cache.total_bytes)} / ${formatBytes(maxBytes)}`,
        summaryLine: `${usedPct}% used · ${formatNumber(cache.total_entries)} entries`,
        mainPct,
        windowPct,
        mainLabel: formatBytes(cache.main_bytes),
        mainTooltip: `Main LFU: ${formatBytes(cache.main_bytes)} (${formatNumber(cache.main_entries)} entries)`,
        windowLabel: formatBytes(cache.window_bytes),
        windowTooltip: `Window LRU: ${formatBytes(cache.window_bytes)} (${formatNumber(cache.window_entries)} entries)`,
        freeLabel: formatBytes(freeBytes),
    };
});

// Row 4 Right: Peak memory + integrated live Engines grid
const rssChartSeries = computed<ChartSeries[]>(() => [
    {
        id: "voicevox",
        label: "VOICEVOX",
        color: "var(--chart-1)",
        values: telemetryGrid.value.slots.map((s) => s.peakVoicevoxRssMb),
    },
    {
        id: "parent",
        label: "Core",
        color: "var(--chart-2)",
        values: telemetryGrid.value.slots.map((s) => s.peakParentRssMb),
    },
    {
        id: "openjtalk",
        label: "Open JTalk",
        color: "var(--chart-3)",
        values: telemetryGrid.value.slots.map((s) => s.peakOjtRssMb),
        dashed: true,
    },
]);

const memoryPeakSubtitle = computed(() => {
    let peak = 0;
    for (const s of telemetryGrid.value.slots) {
        for (const v of [s.peakParentRssMb, s.peakVoicevoxRssMb, s.peakOjtRssMb]) {
            if (typeof v === "number" && v > peak) {
                peak = v;
            }
        }
    }
    return peak > 0 ? `${Math.round(peak)} MB max` : chartRangeLabel.value;
});

const memoryBudgetLabel = computed(() => {
    if (!rt.value) {
        return null;
    }
    if (rt.value.residency.single_engine_active) {
        return "Single-engine lock";
    }
    return rt.value.residency.child_budget_mb
        ? `${rt.value.residency.child_budget_mb} MB budget`
        : "Auto budget";
});

const prewarm24h = computed(() => buildPrewarmSummary(ov.value?.telemetry, "24h"));

interface LiveEngineItem {
    name: string;
    active: boolean;
    status: string;
    mem: string;
    detail: string;
}

const liveEngineRows = computed<LiveEngineItem[]>(() => {
    const cur = ov.value;
    const runtime = rt.value;
    if (!cur || !runtime) {
        return [
            { name: "Core", active: false, status: "-", mem: "-", detail: "Loading..." },
            { name: "VOICEVOX", active: false, status: "-", mem: "-", detail: "Loading..." },
            { name: "Open JTalk", active: false, status: "-", mem: "-", detail: "Loading..." },
            { name: "Chibi-TTS", active: false, status: "-", mem: "-", detail: "Loading..." },
        ];
    }
    const vvParts = [
        `${runtime.voicevox_loaded_slots}/${runtime.residency.policy.max_slots} slots`,
        `${runtime.residency.policy.max_rss_mb} MB cap`,
        `${runtime.residency.recent_vvms} recent VVMs`,
    ];
    if (prewarm24h.value && prewarm24h.value.attempts > 0) {
        vvParts.push(`${formatPercent(prewarm24h.value.hitRate, 0)} prewarm hit`);
    }
    const chibiRunning = runtime.chibi_running ?? cur.chibi_loaded;
    const chibiMem =
        chibiRunning && typeof runtime.chibi_rss_mb === "number" && runtime.chibi_rss_mb > 0
            ? `${runtime.chibi_rss_mb.toFixed(1)} MB`
            : "-";
    return [
        {
            name: "Core",
            active: true,
            status: "Running",
            mem: `${runtime.parent_rss_mb.toFixed(1)} MB`,
            detail: runtime.residency.child_budget_mb
                ? `Go parent · ${runtime.residency.child_budget_mb} MB child budget`
                : "Go parent · Auto budget",
        },
        {
            name: "VOICEVOX",
            active: runtime.voicevox_running,
            status: runtime.voicevox_running
                ? `${runtime.voicevox_loaded_slots}/${runtime.residency.policy.max_slots} slots`
                : "Sleep",
            mem: runtime.voicevox_running ? `${runtime.voicevox_rss_mb.toFixed(1)} MB` : "-",
            detail: vvParts.join(" · "),
        },
        {
            name: "Open JTalk",
            active: runtime.ojt_running,
            status: runtime.ojt_running ? "Running" : "Sleep",
            mem: runtime.ojt_running ? `${runtime.ojt_rss_mb.toFixed(1)} MB` : "-",
            detail: runtime.ojt_running ? "Active subprocess" : "On-demand subprocess",
        },
        {
            name: "Chibi-TTS",
            active: chibiRunning,
            status: chibiRunning ? "Running" : "Sleep",
            mem: chibiMem,
            detail: chibiRunning ? "Active subprocess" : "On-demand subprocess",
        },
    ];
});

const liveEngineSummary = computed(() => {
    if (!ov.value || !rt.value) {
        return "";
    }
    const active = liveEngineRows.value.filter((row) => row.active).length;
    const sleep = liveEngineRows.value.length - active;
    return `${active} active · ${sleep} sleep`;
});

const overviewPending = computed(
    () => (initialPending.value || refreshTask.loading.value) && envelope.value === null,
);
const seriesPending = computed(
    () =>
        (initialPending.value || refreshTask.loading.value || rangeTask.loading.value) &&
        series.value === null,
);
const uptimePending = computed(
    () =>
        (initialPending.value || refreshTask.loading.value || uptimeTask.loading.value) &&
        uptime.value === null,
);
const activityPending = computed(
    () => (initialPending.value || refreshTask.loading.value) && activity.value === null,
);
</script>

<template>
    <AdminPanel
        id="overview"
        title="Overview"
        :flush="true"
        :loading="initialPending || refreshTask.loading.value || rangeTask.loading.value"
        :last-updated="envelope?.checked_at"
        :show-auto-refresh="true"
        :auto-refresh="autoRefresh"
        @refresh="refreshAll(true)"
        @update:auto-refresh="setAutoRefresh"
    >
        <template #controls>
            <SegmentedControl
                :model-value="selectedRange"
                :options="rangeOptions"
                label="Overview time range"
                @update:model-value="selectRange($event)"
            />
        </template>

        <div
            v-if="(envelope && (!envelope.online || !ov)) || refreshError"
            class="border-b border-neutral-200 px-5 py-3 sm:px-6 dark:border-neutral-800"
        >
            <UAlert
                v-if="envelope && (!envelope.online || !ov)"
                color="error"
                variant="subtle"
                icon="i-ph-warning-circle"
                title="Backend unreachable."
                :description="envelope.error"
            />
            <UAlert
                v-else-if="refreshError"
                color="error"
                variant="subtle"
                icon="i-ph-warning-circle"
                :description="refreshError"
            />
        </div>

        <!-- Row 1: Privacy-Safe Operational KPI Strip -->
        <StatGrid :cols="4" :flush="true">
            <StatCard
                label="Discord sessions"
                :value="ov ? formatNumber(ov.active_sessions.length) : '-'"
                unit="active VCs"
                :status-dot="discordDot"
                :meta="discordStatusMeta"
                :meta-tone="discordStatusTone"
                :detail="discordDetail"
            />
            <StatCard
                label="Live sessions"
                :value="ov ? formatNumber(liveSessionCount) : '-'"
                unit="live streams"
                :status-dot="liveDot"
                meta="Live TTS"
                :detail="
                    ov
                        ? liveSessionCount > 0
                            ? 'Active broadcast audio'
                            : 'Idle · Zero active overlays'
                        : 'Loading...'
                "
            />
            <StatCard
                label="Requests"
                :value="requestsKpiValue"
                :meta="selectedRange"
                :detail="requestsKpiDetail"
            />
            <StatCard
                label="Monthly bill"
                to="/admin/cost"
                :value="monthlyUsd !== null ? formatUsd(monthlyUsd) : '-'"
                :meta="monthlyMeta"
                :detail="creditBarSegments.length === 0 ? monthlyFallbackDetail : undefined"
            >
                <template v-if="creditBarSegments.length > 0" #footer>
                    <div
                        class="flex h-1.5 w-full gap-0.5 overflow-hidden rounded-full bg-neutral-200 dark:bg-neutral-800"
                        role="img"
                        :aria-label="`Monthly credit usage ${monthlyMeta ?? ''}`"
                    >
                        <UTooltip
                            v-for="(seg, idx) in creditBarSegments"
                            :key="seg.id"
                            :text="seg.tooltip"
                        >
                            <div
                                class="voicett-anim-seg h-full"
                                :style="{
                                    width: `${seg.widthPct.toFixed(2)}%`,
                                    backgroundColor: seg.color,
                                    '--d': `${idx * 45}ms`,
                                }"
                            />
                        </UTooltip>
                    </div>
                </template>
            </StatCard>
        </StatGrid>

        <!-- Row 2: Uptime & Daily Activity (side-by-side >= 980px, stacked below) -->
        <section
            class="voicett-uptime-activity-wrap border-b border-neutral-200 dark:border-neutral-800"
            aria-label="Uptime and daily activity"
        >
            <div class="voicett-uptime-activity-grid">
                <UptimeStrip
                    :uptime="uptime"
                    :window="selectedUptimeWindow"
                    :loading="uptimePending"
                    :flat="true"
                    @update:window="selectUptimeWindow($event)"
                />
                <ActivityHeatmap
                    :activity="activity"
                    :loading="activityPending"
                    :flat="true"
                    :compact="true"
                />
            </div>
        </section>

        <!-- Row 3: Requests & Synthesis Latency -->
        <section
            class="grid grid-cols-1 divide-y divide-neutral-200 border-b border-neutral-200 xl:grid-cols-2 xl:divide-x xl:divide-y-0 dark:divide-neutral-800 dark:border-neutral-800"
        >
            <StackedBarChart
                title="Requests"
                :subtitle="chartRangeLabel"
                :labels="telemetryGrid.labels"
                :tooltip-labels="telemetryGrid.tooltipLabels"
                :series="requestsChartSeries"
                :show-percent-in-tooltip="true"
                :show-legend-share="true"
                :error-counts="requestsErrorCounts"
                :tooltip-footnotes="requestsTooltipFootnotes"
                empty-value-label="No requests"
                :loading="seriesPending"
                :flat="true"
            >
                <template #controls>
                    <InlineSwitch
                        v-model="requestsChartMode"
                        :options="requestsModeOptions"
                        label="Requests breakdown view"
                    />
                </template>
            </StackedBarChart>

            <LineChart
                title="Synthesis latency"
                :subtitle="latencySubtitle"
                :labels="telemetryGrid.labels"
                :tooltip-labels="telemetryGrid.tooltipLabels"
                :series="latencySeries"
                unit="ms"
                :compact-ticks="true"
                :reference-lines="latencyReferenceLines"
                :tooltip-footnotes="latencyTooltipFootnotes"
                empty-value-label="No syntheses"
                :loading="seriesPending"
                :flat="true"
            >
                <template v-if="latencyRtfLabel" #controls>
                    <span
                        class="font-mono text-[12px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ latencyRtfLabel }}
                    </span>
                </template>
            </LineChart>
        </section>

        <!-- Row 4: Integrated Audio Cache (Hit Rate Chart + Storage Bar) & Peak Memory (+ Live Engines) -->
        <section
            class="grid grid-cols-1 divide-y divide-neutral-200 border-b border-neutral-200 xl:grid-cols-2 xl:divide-x xl:divide-y-0 dark:divide-neutral-800 dark:border-neutral-800"
        >
            <LineChart
                title="Audio cache"
                :subtitle="cacheHitSubtitle"
                :labels="telemetryGrid.labels"
                :tooltip-labels="telemetryGrid.tooltipLabels"
                :series="cacheHitSeries"
                unit="%"
                :y-max-override="100"
                :tooltip-footnotes="cacheHitTooltipFootnotes"
                empty-value-label="No cache activity"
                :loading="seriesPending"
                :flat="true"
            >
                <template v-if="audioCacheStorage" #controls>
                    <span
                        class="font-mono text-[12px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ audioCacheStorage.ratioHeader }}
                    </span>
                </template>

                <template v-if="audioCacheStorage" #footer>
                    <div class="mt-auto border-t border-neutral-100 pt-4 dark:border-neutral-900">
                        <div class="mb-2 flex items-baseline justify-between gap-2 text-[12px]/4">
                            <span class="text-neutral-500 dark:text-neutral-400">
                                Storage allocation
                            </span>
                            <span
                                class="font-mono tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                {{ audioCacheStorage.summaryLine }}
                            </span>
                        </div>
                        <div
                            class="flex h-2 w-full gap-0.5 overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
                        >
                            <UTooltip
                                v-if="audioCacheStorage.mainPct > 0"
                                :text="audioCacheStorage.mainTooltip"
                            >
                                <div
                                    class="voicett-anim-seg h-full bg-neutral-950 dark:bg-white"
                                    :style="{ width: `${audioCacheStorage.mainPct.toFixed(2)}%` }"
                                />
                            </UTooltip>
                            <UTooltip
                                v-if="audioCacheStorage.windowPct > 0"
                                :text="audioCacheStorage.windowTooltip"
                            >
                                <div
                                    class="voicett-anim-seg h-full bg-neutral-400 dark:bg-neutral-500"
                                    :style="{
                                        width: `${audioCacheStorage.windowPct.toFixed(2)}%`,
                                        '--d': '45ms',
                                    }"
                                />
                            </UTooltip>
                        </div>
                        <div
                            class="mt-2.5 flex flex-wrap items-center justify-between gap-x-4 gap-y-1 font-mono text-[11.5px]/4 tabular-nums text-neutral-600 dark:text-neutral-300"
                        >
                            <span class="inline-flex items-center gap-1.5">
                                <span class="size-1.5 rounded-full bg-neutral-950 dark:bg-white" />
                                Main LFU
                                <strong class="font-medium text-neutral-950 dark:text-white">
                                    {{ audioCacheStorage.mainLabel }}
                                </strong>
                            </span>
                            <span class="inline-flex items-center gap-1.5">
                                <span
                                    class="size-1.5 rounded-full bg-neutral-400 dark:bg-neutral-500"
                                />
                                Window LRU
                                <strong class="font-medium text-neutral-950 dark:text-white">
                                    {{ audioCacheStorage.windowLabel }}
                                </strong>
                            </span>
                            <span
                                class="inline-flex items-center gap-1.5 text-neutral-500 dark:text-neutral-400"
                            >
                                <span
                                    class="size-1.5 rounded-full bg-neutral-200 dark:bg-neutral-800"
                                />
                                Free {{ audioCacheStorage.freeLabel }}
                            </span>
                        </div>
                    </div>
                </template>
            </LineChart>

            <LineChart
                title="Peak memory"
                :subtitle="memoryPeakSubtitle"
                :labels="telemetryGrid.labels"
                :tooltip-labels="telemetryGrid.tooltipLabels"
                :series="rssChartSeries"
                unit="MB"
                empty-value-label="Idle (no samples)"
                :loading="seriesPending"
                :flat="true"
            >
                <template v-if="memoryBudgetLabel" #controls>
                    <span
                        class="font-mono text-[12px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ memoryBudgetLabel }}
                    </span>
                </template>

                <template #footer>
                    <div class="mt-auto border-t border-neutral-100 pt-4 dark:border-neutral-900">
                        <div class="mb-2 flex items-baseline justify-between gap-2 text-[12px]/4">
                            <span class="text-neutral-500 dark:text-neutral-400">Engines</span>
                            <span
                                v-if="liveEngineSummary"
                                class="font-mono tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                {{ liveEngineSummary }}
                            </span>
                        </div>
                        <div class="grid grid-cols-1 gap-x-6 gap-y-1.5 sm:grid-cols-2">
                            <UTooltip
                                v-for="eng in liveEngineRows"
                                :key="eng.name"
                                :text="eng.detail"
                            >
                                <div class="flex items-center justify-between gap-2 py-0.5">
                                    <div class="flex min-w-0 items-center gap-2">
                                        <span
                                            class="size-1.5 shrink-0 rounded-full"
                                            :class="
                                                eng.active
                                                    ? 'bg-emerald-500'
                                                    : 'bg-neutral-300 dark:bg-neutral-700'
                                            "
                                            aria-hidden="true"
                                        />
                                        <span
                                            class="truncate text-[12.5px]/4 font-medium text-neutral-950 dark:text-white"
                                        >
                                            {{ eng.name }}
                                        </span>
                                        <span
                                            class="truncate font-mono text-[11.5px]/4 text-neutral-500 dark:text-neutral-400"
                                        >
                                            {{ eng.status }}
                                        </span>
                                    </div>
                                    <span
                                        class="shrink-0 font-mono text-[11.5px]/4 font-medium tabular-nums"
                                        :class="
                                            eng.mem === '-'
                                                ? 'text-neutral-400 dark:text-neutral-600'
                                                : 'text-neutral-950 dark:text-white'
                                        "
                                    >
                                        {{ eng.mem }}
                                    </span>
                                </div>
                            </UTooltip>
                        </div>
                    </div>
                </template>
            </LineChart>
        </section>

        <!-- Row 5: Voices & Engines + Prewarm directly visible (Zero tabs) -->
        <section
            class="grid grid-cols-1 divide-y divide-neutral-200 xl:grid-cols-2 xl:divide-x xl:divide-y-0 dark:divide-neutral-800"
        >
            <AdminOverviewVoicesEnginesCard
                :overview="ov"
                :pending="overviewPending"
                :flat="true"
            />
            <AdminUsagePrewarmSection
                :overview="ov"
                :range="selectedRange"
                :pending="overviewPending"
                :flat="true"
            />
        </section>
    </AdminPanel>
</template>
