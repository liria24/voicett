<script setup lang="ts">
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type {
    AdminDailyActivityResponse,
    AdminGuildsResponse,
    AdminTimeSeriesResponse,
    TimeRange,
} from "~~/shared/types/voicett";
import { buildContiguousTelemetryGrid } from "~~/shared/utils/timeseries-grid";

import type { UsageCacheSummary } from "~/components/admin/usage/BreakdownsSection.vue";
import type { ChartSeries } from "~/components/LineChart.vue";
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import type { StackedBarSeries } from "~/components/StackedBarChart.vue";
import { adminClientCache } from "~/utils/admin-cache";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Usage - voicett",
});

const RANGE_CACHE_TTL_MS = 30_000;
const OVERVIEW_CACHE_TTL_MS = 30_000;
const ACTIVITY_CACHE_TTL_MS = 300_000;

interface UsageInitialPayload {
    overview: OverviewEnvelope | null;
    series: AdminTimeSeriesResponse | null;
    guilds: AdminGuildsResponse | null;
    activity: AdminDailyActivityResponse | null;
}

const selectedRange = ref<TimeRange>("7d");
const errorMessage = ref<string | null>(null);
const { timeZone, timeZoneLabel } = useAdminTimeZone();

const rangeOptions: readonly SegmentedOption<TimeRange>[] = [
    { value: "24h", label: "24h" },
    { value: "7d", label: "7d" },
    { value: "30d", label: "30d" },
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
            adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getOverview())
                : adminClientCache
                      .dedup("overview", () => reqFetch<OverviewEnvelope>("/api/admin/overview"))
                      .catch(onErr),
            adminClientCache.isSeriesFresh(range, RANGE_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getSeries(range))
                : adminClientCache
                      .dedup(`timeseries:${range}`, () =>
                          reqFetch<AdminTimeSeriesResponse>("/api/admin/timeseries", {
                              query: { range },
                          }),
                      )
                      .catch(onErr),
            adminClientCache.isGuildsFresh(range, RANGE_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getGuilds(range))
                : adminClientCache
                      .dedup(`guilds:${range}:100`, () =>
                          reqFetch<AdminGuildsResponse>("/api/admin/guilds", {
                              query: { range, limit: 100 },
                          }),
                      )
                      .catch(onErr),
            adminClientCache.isDailyActivityFresh(ACTIVITY_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getDailyActivity())
                : adminClientCache
                      .dedup("activity:365", () =>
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
            () => adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS),
            (v) => adminClientCache.setOverview(v),
        );
    }
    if (payload.series) {
        if (stateRevision === 0 && selectedRange.value === "7d") {
            series.value = payload.series;
        }
        seedClientCache(
            payload.series,
            () => adminClientCache.isSeriesFresh("7d", RANGE_CACHE_TTL_MS),
            (v) => adminClientCache.setSeries("7d", v),
        );
    }
    if (payload.guilds) {
        if (stateRevision === 0 && selectedRange.value === "7d") {
            guilds.value = payload.guilds;
        }
        seedClientCache(
            payload.guilds,
            () => adminClientCache.isGuildsFresh("7d", RANGE_CACHE_TTL_MS),
            (v) => adminClientCache.setGuilds("7d", v),
        );
    }
    if (payload.activity) {
        if (stateRevision === 0) {
            activity.value = payload.activity;
        }
        seedClientCache(
            payload.activity,
            () => adminClientCache.isDailyActivityFresh(ACTIVITY_CACHE_TTL_MS),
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
        adminClientCache.isSeriesFresh(range, RANGE_CACHE_TTL_MS) &&
        adminClientCache.isGuildsFresh(range, RANGE_CACHE_TTL_MS)
    ) {
        rangeTask.abort();
        return;
    }

    await rangeTask.run(async ({ signal, isCurrent }) => {
        try {
            const [tsRes, gRes] = await Promise.all([
                fetch(`/api/admin/timeseries?range=${range}`, { signal }),
                fetch(`/api/admin/guilds?range=${range}&limit=100`, { signal }),
            ]);
            for (const res of [tsRes, gRes]) {
                if (handleAuthFailure(res)) {
                    return;
                }
            }
            if (!isCurrent()) {
                return;
            }
            if (!tsRes.ok || !gRes.ok) {
                errorMessage.value = "Failed to load usage metrics for this range.";
            }
            if (tsRes.ok) {
                const data = (await tsRes.json()) as AdminTimeSeriesResponse;
                if (isCurrent()) {
                    adminClientCache.setSeries(range, data);
                    if (selectedRange.value === range) {
                        series.value = data;
                    }
                }
            }
            if (gRes.ok) {
                const data = (await gRes.json()) as AdminGuildsResponse;
                if (isCurrent()) {
                    adminClientCache.setGuilds(range, data);
                    if (selectedRange.value === range) {
                        guilds.value = data;
                    }
                }
            }
        } catch {
            if (isCurrent()) {
                errorMessage.value = "Failed to load usage metrics for this range.";
            }
        }
    });
}

async function loadAll(force = false): Promise<void> {
    if (force) {
        stateRevision++;
    }
    const range = selectedRange.value;
    errorMessage.value = null;
    const refreshParam = force ? "&refresh=1" : "";

    const needOverview = force || !adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS);
    const needActivity = force || !adminClientCache.isDailyActivityFresh(ACTIVITY_CACHE_TTL_MS);
    const needSeries = force || !adminClientCache.isSeriesFresh(range, RANGE_CACHE_TTL_MS);
    const needGuilds = force || !adminClientCache.isGuildsFresh(range, RANGE_CACHE_TTL_MS);

    const tasks: Promise<void>[] = [];

    if (needOverview || needActivity) {
        tasks.push(
            baseTask.run(async ({ signal, isCurrent }) => {
                try {
                    const [ovRes, actRes] = await Promise.all([
                        needOverview
                            ? fetch(`/api/admin/overview${force ? "?refresh=1" : ""}`, { signal })
                            : Promise.resolve(null),
                        needActivity
                            ? fetch(`/api/admin/activity?days=365${refreshParam}`, { signal })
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
                    if (ovRes && ovRes.ok) {
                        const data = (await ovRes.json()) as OverviewEnvelope;
                        if (isCurrent()) {
                            envelope.value = data;
                            adminClientCache.setOverview(data);
                        }
                    }
                    if (actRes && actRes.ok) {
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
            rangeTask.run(async ({ signal, isCurrent }) => {
                try {
                    const [tsRes, gRes] = await Promise.all([
                        needSeries
                            ? fetch(`/api/admin/timeseries?range=${range}${refreshParam}`, {
                                  signal,
                              })
                            : Promise.resolve(null),
                        needGuilds
                            ? fetch(`/api/admin/guilds?range=${range}&limit=100${refreshParam}`, {
                                  signal,
                              })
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
                    if (force && ((tsRes && !tsRes.ok) || (gRes && !gRes.ok))) {
                        errorMessage.value = "Some usage metrics failed to refresh.";
                    }
                    if (tsRes && tsRes.ok) {
                        const data = (await tsRes.json()) as AdminTimeSeriesResponse;
                        if (isCurrent()) {
                            adminClientCache.setSeries(range, data);
                            if (selectedRange.value === range) {
                                series.value = data;
                            }
                        }
                    }
                    if (gRes && gRes.ok) {
                        const data = (await gRes.json()) as AdminGuildsResponse;
                        if (isCurrent()) {
                            adminClientCache.setGuilds(range, data);
                            if (selectedRange.value === range) {
                                guilds.value = data;
                            }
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

const chartSubtitle = computed(() => `${selectedRange.value} · ${timeZoneLabel.value}`);

const providerVolumeSeries = computed<StackedBarSeries[]>(() => [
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
]);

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

        <ActivityHeatmap :activity="activity" :loading="activityPending" />

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
            <StackedBarChart
                title="Requests by engine"
                :subtitle="chartSubtitle"
                :labels="telemetryGrid.labels"
                :tooltip-labels="telemetryGrid.tooltipLabels"
                :series="providerVolumeSeries"
                empty-value-label="No requests"
                :loading="seriesPending"
            />
            <LineChart
                title="Synthesis latency"
                :subtitle="chartSubtitle"
                :labels="telemetryGrid.labels"
                :tooltip-labels="telemetryGrid.tooltipLabels"
                :series="latencySeries"
                unit="ms"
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

        <AdminUsageGuildsTable
            :guilds="guilds?.guilds ?? []"
            :range="selectedRange"
            :total-dict-entries="ov?.store.total_dict_entries"
            :pending="guildsPending"
        />
    </AdminPanel>
</template>
