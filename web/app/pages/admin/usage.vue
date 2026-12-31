<script setup lang="ts">
import type {
    ChartKpiItem,
    ChartReferenceLine,
    ChartTooltipNote,
    OverviewEnvelope,
} from "~~/shared/types/dashboard";
import type {
    AdminDailyActivityResponse,
    AdminGuildsResponse,
    AdminTimeSeriesResponse,
    TimeRange,
} from "~~/shared/types/voicett";
import { computeUsageRangeSummary } from "~~/shared/utils/chart-insights";
import { formatNumber, formatPercent } from "~~/shared/utils/format";
import {
    buildContiguousTelemetryGrid,
    buildTelemetryOutcomeSeries,
} from "~~/shared/utils/timeseries-grid";

import type { UsageCacheSummary } from "~/components/admin/usage/BreakdownsSection.vue";
import type { ChartSeries } from "~/components/LineChart.vue";
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import type { StackedBarSeries } from "~/components/StackedBarChart.vue";
import { adminClientCache } from "~/utils/admin-cache";
import { ADMIN_CACHE_TTLS, ADMIN_DEDUP_KEYS, ADMIN_ENDPOINTS } from "~/utils/admin-resources";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Usage - voicett",
});

interface UsageInitialPayload {
    overview: OverviewEnvelope | null;
    series: AdminTimeSeriesResponse | null;
    guilds: AdminGuildsResponse | null;
    activity: AdminDailyActivityResponse | null;
}

const selectedRange = ref<TimeRange>("7d");
const requestsChartMode = ref<"engine" | "outcome">("engine");
const errorMessage = ref<string | null>(null);
const { timeZone, timeZoneLabel } = useAdminTimeZone();

const rangeOptions: readonly SegmentedOption<TimeRange>[] = [
    { value: "24h", label: "24h" },
    { value: "7d", label: "7d" },
    { value: "30d", label: "30d" },
];

const requestsModeOptions: readonly SegmentedOption<"engine" | "outcome">[] = [
    { value: "engine", label: "Engine" },
    { value: "outcome", label: "Outcome" },
];

const reqFetch = useRequestFetch();
const { handleAuthFailure, handleFetchError } = useAdminAuth();
let stateRevision = 0;

const { data: initialData, pending: initialPending } = await useAsyncData<UsageInitialPayload>(
    "admin-usage-initial",
    async () => {
        const range = selectedRange.value;
        let failed = false;
        const onErr = (err: unknown): null => {
            if (!handleFetchError(err)) {
                failed = true;
            }
            return null;
        };
        const [ov, ts, g, act] = await Promise.all([
            adminClientCache.isOverviewFresh(ADMIN_CACHE_TTLS.overview)
                ? Promise.resolve(adminClientCache.getOverview())
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.overview, () =>
                          reqFetch<OverviewEnvelope>("/api/admin/overview"),
                      )
                      .catch(onErr),
            adminClientCache.isSeriesFresh(range, ADMIN_CACHE_TTLS.range)
                ? Promise.resolve(adminClientCache.getSeries(range))
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.timeseries(range), () =>
                          reqFetch<AdminTimeSeriesResponse>("/api/admin/timeseries", {
                              query: { range },
                          }),
                      )
                      .catch(onErr),
            adminClientCache.isGuildsFresh(range, ADMIN_CACHE_TTLS.range)
                ? Promise.resolve(adminClientCache.getGuilds(range))
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.guilds(range), () =>
                          reqFetch<AdminGuildsResponse>("/api/admin/guilds", {
                              query: { range, limit: 100 },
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
        if (failed && import.meta.client && !ov && !ts && !g && !act) {
            errorMessage.value = "Failed to load usage metrics. Try again shortly.";
        }
        return { overview: ov, series: ts, guilds: g, activity: act };
    },
    { lazy: true },
);

const envelope = shallowRef<OverviewEnvelope | null>(
    initialData.value?.overview ?? adminClientCache.getOverview(),
);
const series = shallowRef<AdminTimeSeriesResponse | null>(
    initialData.value?.series ?? adminClientCache.getSeries("7d"),
);
const guilds = shallowRef<AdminGuildsResponse | null>(
    initialData.value?.guilds ?? adminClientCache.getGuilds("7d"),
);
const activity = shallowRef<AdminDailyActivityResponse | null>(
    initialData.value?.activity ?? adminClientCache.getDailyActivity(),
);

function applyInitialUsagePayload(payload: UsageInitialPayload | null | undefined): void {
    if (!payload) {
        return;
    }
    if (payload.overview) {
        if (stateRevision === 0) {
            envelope.value = payload.overview;
        }
        seedClientCache(
            payload.overview,
            () => adminClientCache.isOverviewFresh(ADMIN_CACHE_TTLS.overview),
            (v) => adminClientCache.setOverview(v),
        );
    }
    if (payload.series) {
        if (stateRevision === 0 && selectedRange.value === "7d") {
            series.value = payload.series;
        }
        seedClientCache(
            payload.series,
            () => adminClientCache.isSeriesFresh("7d", ADMIN_CACHE_TTLS.range),
            (v) => adminClientCache.setSeries("7d", v),
        );
    }
    if (payload.guilds) {
        if (stateRevision === 0 && selectedRange.value === "7d") {
            guilds.value = payload.guilds;
        }
        seedClientCache(
            payload.guilds,
            () => adminClientCache.isGuildsFresh("7d", ADMIN_CACHE_TTLS.range),
            (v) => adminClientCache.setGuilds("7d", v),
        );
    }
    if (payload.activity) {
        if (stateRevision === 0) {
            activity.value = payload.activity;
        }
        seedClientCache(
            payload.activity,
            () => adminClientCache.isDailyActivityFresh(ADMIN_CACHE_TTLS.activity),
            (v) => adminClientCache.setDailyActivity(v),
        );
    }
}

applyInitialUsagePayload(initialData.value);
watch(initialData, (payload) => {
    applyInitialUsagePayload(payload);
});

// Keep base metadata/activity fetches independent from range toggles so switching 24h/7d/30d
// never aborts an in-flight overview or 365d activity request.
const baseTask = useAbortableTask();
const rangeTask = useAbortableTask();

async function fetchRangePair(options: {
    range: TimeRange;
    needSeries: boolean;
    needGuilds: boolean;
    force: boolean;
    reportErrors: boolean;
    partialErrorMsg: string;
    catchErrorMsg: string;
}): Promise<void> {
    await rangeTask.run(async ({ signal, isCurrent }) => {
        try {
            const [tsRes, gRes] = await Promise.all([
                options.needSeries
                    ? fetch(ADMIN_ENDPOINTS.timeseries(options.range, options.force), { signal })
                    : Promise.resolve(null),
                options.needGuilds
                    ? fetch(ADMIN_ENDPOINTS.guilds(options.range, 100, options.force), { signal })
                    : Promise.resolve(null),
            ]);
            for (const res of [tsRes, gRes]) {
                if (res && handleAuthFailure(res)) {
                    return;
                }
            }
            if (!isCurrent()) {
                return;
            }
            if (options.reportErrors && ((tsRes && !tsRes.ok) || (gRes && !gRes.ok))) {
                errorMessage.value = options.partialErrorMsg;
            }
            if (tsRes?.ok) {
                const data = (await tsRes.json()) as AdminTimeSeriesResponse;
                if (isCurrent()) {
                    adminClientCache.setSeries(options.range, data);
                    if (selectedRange.value === options.range) {
                        series.value = data;
                    }
                }
            }
            if (gRes?.ok) {
                const data = (await gRes.json()) as AdminGuildsResponse;
                if (isCurrent()) {
                    adminClientCache.setGuilds(options.range, data);
                    if (selectedRange.value === options.range) {
                        guilds.value = data;
                    }
                }
            }
        } catch {
            if (options.reportErrors && isCurrent()) {
                errorMessage.value = options.catchErrorMsg;
            }
        }
    });
}

async function selectRange(range: TimeRange): Promise<void> {
    stateRevision++;
    selectedRange.value = range;
    errorMessage.value = null;
    const cachedSeries = adminClientCache.getSeries(range);
    const cachedGuilds = adminClientCache.getGuilds(range);
    series.value = cachedSeries;
    guilds.value = cachedGuilds;

    if (
        cachedSeries &&
        cachedGuilds &&
        adminClientCache.isSeriesFresh(range, ADMIN_CACHE_TTLS.range) &&
        adminClientCache.isGuildsFresh(range, ADMIN_CACHE_TTLS.range)
    ) {
        rangeTask.abort();
        return;
    }

    await fetchRangePair({
        range,
        needSeries: true,
        needGuilds: true,
        force: false,
        reportErrors: true,
        partialErrorMsg: "Failed to load usage metrics for this range.",
        catchErrorMsg: "Failed to load usage metrics for this range.",
    });
}

async function loadAll(force = false): Promise<void> {
    if (force) {
        stateRevision++;
    }
    const range = selectedRange.value;
    errorMessage.value = null;

    const needOverview = force || !adminClientCache.isOverviewFresh(ADMIN_CACHE_TTLS.overview);
    const needActivity = force || !adminClientCache.isDailyActivityFresh(ADMIN_CACHE_TTLS.activity);
    const needSeries = force || !adminClientCache.isSeriesFresh(range, ADMIN_CACHE_TTLS.range);
    const needGuilds = force || !adminClientCache.isGuildsFresh(range, ADMIN_CACHE_TTLS.range);

    const tasks: Promise<void>[] = [];

    if (needOverview || needActivity) {
        tasks.push(
            baseTask.run(async ({ signal, isCurrent }) => {
                try {
                    const [ovRes, actRes] = await Promise.all([
                        needOverview
                            ? fetch(ADMIN_ENDPOINTS.overview(force), { signal })
                            : Promise.resolve(null),
                        needActivity
                            ? fetch(ADMIN_ENDPOINTS.activity(365, force), { signal })
                            : Promise.resolve(null),
                    ]);
                    for (const res of [ovRes, actRes]) {
                        if (res && handleAuthFailure(res)) {
                            return;
                        }
                    }
                    if (!isCurrent()) {
                        return;
                    }
                    if (force && ((ovRes && !ovRes.ok) || (actRes && !actRes.ok))) {
                        errorMessage.value = "Some usage metrics failed to refresh.";
                    }
                    if (ovRes?.ok) {
                        const data = (await ovRes.json()) as OverviewEnvelope;
                        if (isCurrent()) {
                            envelope.value = data;
                            adminClientCache.setOverview(data);
                        }
                    }
                    if (actRes?.ok) {
                        const data = (await actRes.json()) as AdminDailyActivityResponse;
                        if (isCurrent()) {
                            activity.value = data;
                            adminClientCache.setDailyActivity(data);
                        }
                    }
                } catch {
                    if (force && isCurrent()) {
                        errorMessage.value = "Failed to refresh usage metrics.";
                    }
                }
            }),
        );
    }

    if (needSeries || needGuilds) {
        tasks.push(
            fetchRangePair({
                range,
                needSeries,
                needGuilds,
                force,
                reportErrors: force,
                partialErrorMsg: "Some usage metrics failed to refresh.",
                catchErrorMsg: "Failed to refresh usage metrics.",
            }),
        );
    }

    if (tasks.length > 0) {
        await Promise.all(tasks);
    }
}

onMounted(() => {
    if (!initialPending.value) {
        void loadAll(false);
    }
});

const ov = computed(() => envelope.value?.overview ?? null);

const telemetryGrid = computed(() =>
    buildContiguousTelemetryGrid(series.value, selectedRange.value, timeZone.value),
);

const usageSummary = computed(() =>
    computeUsageRangeSummary(telemetryGrid.value, selectedRange.value),
);

const chartSubtitle = computed(() => `${selectedRange.value} · ${timeZoneLabel.value}`);

const requestsChartTitle = computed(() =>
    requestsChartMode.value === "engine" ? "Requests by engine" : "Requests by outcome",
);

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

const requestsChartKpis = computed<ChartKpiItem[]>(() => {
    if (!telemetryGrid.value.hasData) {
        return [];
    }
    const s = usageSummary.value;
    const items: ChartKpiItem[] = [
        {
            id: "total",
            label: "Total",
            value: formatNumber(s.totalRequests),
            sub: s.totalRequests > 0 ? `${formatPercent(s.cacheHitRate)} cache` : undefined,
        },
        {
            id: "peak",
            label: "Peak",
            value: s.peakRequests > 0 ? `${formatNumber(s.peakRequests)}${s.slotUnitSuffix}` : "-",
            sub: s.peakRequests > 0 && s.peakSlotLabel ? s.peakSlotLabel : undefined,
        },
        {
            id: "vcs",
            label: "Peak VCs",
            value: formatNumber(s.peakActiveVcs),
        },
    ];
    if (s.errors > 0) {
        items.push({
            id: "errors",
            label: "Errors",
            value: formatNumber(s.errors),
            sub: `(${formatPercent(s.errorRate)})`,
            dotColor: "var(--chart-err)",
            tone: "error",
        });
    }
    return items;
});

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
            notes.push({
                value: `${formatNumber(slot.errors)} err`,
                tone: "error",
            });
        }
        return notes.length > 0 ? notes : null;
    }),
);

const latencySeries = computed<ChartSeries[]>(() => [
    {
        id: "p95",
        label: "P95 (ms)",
        color: "var(--chart-1)",
        values: telemetryGrid.value.slots.map((s) => s.p95Ms),
    },
    {
        id: "p50",
        label: "P50 (ms)",
        color: "var(--chart-2)",
        values: telemetryGrid.value.slots.map((s) => s.p50Ms),
        dashed: true,
    },
]);

const latencyChartKpis = computed<ChartKpiItem[]>(() => {
    if (!telemetryGrid.value.hasData) {
        return [];
    }
    const s = usageSummary.value;
    const rtfDot =
        s.weightedRtf === null
            ? undefined
            : s.weightedRtf >= 1
              ? "var(--chart-err)"
              : s.weightedRtf >= 0.8
                ? "var(--chart-warn)"
                : "var(--chart-hit)";
    const rtfTone =
        s.weightedRtf === null
            ? "default"
            : s.weightedRtf >= 1
              ? "error"
              : s.weightedRtf >= 0.8
                ? "warn"
                : "default";

    return [
        {
            id: "p50",
            label: "Weighted P50",
            value: s.weightedP50Ms !== null ? `${formatNumber(s.weightedP50Ms)} ms` : "-",
            sub: s.synthesized > 0 ? `${formatNumber(s.synthesized)} synth` : undefined,
        },
        {
            id: "p95",
            label: "Peak P95",
            value: s.peakP95Ms !== null ? `${formatNumber(s.peakP95Ms)} ms` : "-",
            sub: s.peakP95SlotLabel ?? undefined,
        },
        {
            id: "rtf",
            label: "Avg RTF",
            value: s.weightedRtf !== null ? `${s.weightedRtf.toFixed(2)}x` : "-",
            dotColor: rtfDot,
            tone: rtfTone,
        },
    ];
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
            label: `avg P50 ${formatNumber(p50)} ms`,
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
        if (slot.peakActiveVcs > 0) {
            parts.push(`${slot.peakActiveVcs} ${slot.peakActiveVcs === 1 ? "VC" : "VCs"}`);
        }
        return parts.length > 0 ? [{ value: parts.join(" · ") }] : null;
    }),
);

const rangeCacheSummary = computed<UsageCacheSummary | null>(() => {
    const rawBuckets = series.value?.buckets;
    if (rawBuckets) {
        let requests = 0;
        let cacheHits = 0;
        let errors = 0;
        for (const b of rawBuckets) {
            requests += b.requests;
            cacheHits += b.cache_hits;
            errors += b.errors;
        }
        const synthesized = Math.max(0, requests - cacheHits - errors);
        return {
            requests,
            cacheHits,
            synthesized,
            errors,
            hitRate: requests > 0 ? cacheHits / requests : 0,
        };
    }
    if (ov.value && (selectedRange.value === "24h" || selectedRange.value === "7d")) {
        const win =
            selectedRange.value === "24h"
                ? ov.value.telemetry.last_24h
                : ov.value.telemetry.last_7d;
        const synthesized = Math.max(0, win.requests - win.cache_hits - win.errors);
        return {
            requests: win.requests,
            cacheHits: win.cache_hits,
            synthesized,
            errors: win.errors,
            hitRate: win.cache_hit_rate,
        };
    }
    return null;
});

const lastUpdated = computed(() => series.value?.timestamp ?? envelope.value?.checked_at);
const overviewPending = computed(
    () => (initialPending.value || baseTask.loading.value) && envelope.value === null,
);
const activityPending = computed(
    () => (initialPending.value || baseTask.loading.value) && activity.value === null,
);
const seriesPending = computed(
    () => (initialPending.value || rangeTask.loading.value) && series.value === null,
);
const guildsPending = computed(
    () => (initialPending.value || rangeTask.loading.value) && guilds.value === null,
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
        void loadAll(true);
    },
});
</script>

<template>
    <AdminPanel
        id="usage"
        title="Usage"
        :loading="initialPending || baseTask.loading.value || rangeTask.loading.value"
        :last-updated="lastUpdated"
        @refresh="loadAll(true)"
    >
        <template #controls>
            <SegmentedControl
                :model-value="selectedRange"
                :options="rangeOptions"
                label="Time range"
                @update:model-value="selectRange($event)"
            />
        </template>

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            icon="i-ph-warning-circle"
            :description="errorMessage"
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

        <ActivityHeatmap :activity="activity" :loading="activityPending" />

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
            <StackedBarChart
                :title="requestsChartTitle"
                :subtitle="chartSubtitle"
                :labels="telemetryGrid.labels"
                :tooltip-labels="telemetryGrid.tooltipLabels"
                :series="requestsChartSeries"
                :kpis="requestsChartKpis"
                :expected-kpis="3"
                :show-percent-in-tooltip="true"
                :show-legend-share="true"
                :error-counts="requestsErrorCounts"
                :tooltip-footnotes="requestsTooltipFootnotes"
                empty-value-label="No requests"
                :loading="seriesPending"
            >
                <template #controls>
                    <SegmentedControl
                        v-model="requestsChartMode"
                        :options="requestsModeOptions"
                        label="Requests breakdown view"
                        size="xs"
                    />
                </template>
            </StackedBarChart>
            <LineChart
                title="Synthesis latency"
                :subtitle="chartSubtitle"
                :labels="telemetryGrid.labels"
                :tooltip-labels="telemetryGrid.tooltipLabels"
                :series="latencySeries"
                unit="ms"
                :compact-ticks="true"
                :kpis="latencyChartKpis"
                :expected-kpis="3"
                :reference-lines="latencyReferenceLines"
                :tooltip-footnotes="latencyTooltipFootnotes"
                empty-value-label="No syntheses"
                :loading="seriesPending"
            />
        </div>

        <AdminUsageBreakdownsSection
            :overview="ov"
            :range="selectedRange"
            :cache-summary="rangeCacheSummary"
            :pending="overviewPending"
            :cache-pending="seriesPending && rangeCacheSummary === null"
        />

        <AdminUsagePrewarmSection
            :overview="ov"
            :range="selectedRange"
            :pending="overviewPending"
        />

        <AdminUsageGuildsTable
            :guilds="guilds?.guilds ?? []"
            :range="selectedRange"
            :total-dict-entries="ov?.store.total_dict_entries"
            :pending="guildsPending"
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
