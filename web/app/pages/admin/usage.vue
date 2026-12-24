<script setup lang="ts">
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type {
    AdminDailyActivityResponse,
    AdminGuildsResponse,
    AdminTimeSeriesResponse,
    TimeRange,
} from "~~/shared/types/voicett";
import { formatNumber, formatPercent, formatShortTime } from "~~/shared/utils/format";

import type { ChartSeries } from "~/components/LineChart.vue";
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";

definePageMeta({
    layout: "admin",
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

const rangeOptions: readonly SegmentedOption<TimeRange>[] = [
    { value: "24h", label: "24h" },
    { value: "7d", label: "7d" },
    { value: "30d", label: "30d" },
];

const reqFetch = useRequestFetch();
const { handleAuthFailure } = useAdminAuth();

const { data: initialData } = await useAsyncData<UsageInitialPayload>(
    "admin-usage-initial",
    async () => {
        const range = selectedRange.value;
        const [ov, ts, g, act] = await Promise.all([
            adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getOverview())
                : adminClientCache.dedup("overview", () =>
                      reqFetch<OverviewEnvelope>("/api/admin/overview").catch(() => null),
                  ),
            adminClientCache.isSeriesFresh(range, RANGE_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getSeries(range))
                : adminClientCache.dedup(`timeseries:${range}`, () =>
                      reqFetch<AdminTimeSeriesResponse>("/api/admin/timeseries", {
                          query: { range },
                      }).catch(() => null),
                  ),
            adminClientCache.isGuildsFresh(range, RANGE_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getGuilds(range))
                : adminClientCache.dedup(`guilds:${range}:100`, () =>
                      reqFetch<AdminGuildsResponse>("/api/admin/guilds", {
                          query: { range, limit: 100 },
                      }).catch(() => null),
                  ),
            adminClientCache.isDailyActivityFresh(ACTIVITY_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getDailyActivity())
                : adminClientCache.dedup("activity:365", () =>
                      reqFetch<AdminDailyActivityResponse>("/api/admin/activity", {
                          query: { days: 365 },
                      }).catch(() => null),
                  ),
        ]);
        return { overview: ov, series: ts, guilds: g, activity: act };
    },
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

seedClientCache(
    initialData.value?.overview,
    () => adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS),
    (v) => adminClientCache.setOverview(v),
);
seedClientCache(
    initialData.value?.series,
    () => adminClientCache.isSeriesFresh("7d", RANGE_CACHE_TTL_MS),
    (v) => adminClientCache.setSeries("7d", v),
);
seedClientCache(
    initialData.value?.guilds,
    () => adminClientCache.isGuildsFresh("7d", RANGE_CACHE_TTL_MS),
    (v) => adminClientCache.setGuilds("7d", v),
);
seedClientCache(
    initialData.value?.activity,
    () => adminClientCache.isDailyActivityFresh(ACTIVITY_CACHE_TTL_MS),
    (v) => adminClientCache.setDailyActivity(v),
);

// Keep base metadata/activity fetches independent from range toggles so switching 24h/7d/30d
// never aborts an in-flight overview or 365d activity request.
const baseTask = useAbortableTask();
const rangeTask = useAbortableTask();

async function selectRange(range: TimeRange): Promise<void> {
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
    void loadAll(false);
});

const ov = computed(() => envelope.value?.overview ?? null);
const buckets = computed(() => series.value?.buckets ?? []);

const cacheHit7dDetail = computed(() => {
    if (!ov.value) {
        return undefined;
    }
    const last7 = ov.value.telemetry.last_7d;
    const base = `${formatNumber(last7.requests)} reqs`;
    return last7.errors > 0 ? `${base} · ${last7.errors} err` : base;
});

const chartLabels = computed(() =>
    buckets.value.map((b) => formatShortTime(b.window_start, selectedRange.value)),
);

const providerVolumeSeries = computed<ChartSeries[]>(() => [
    {
        id: "voicevox",
        label: "VOICEVOX",
        color: "var(--chart-1)",
        values: buckets.value.map((b) => b.voicevox_requests),
    },
    {
        id: "chibi",
        label: "Chibi-TTS",
        color: "var(--chart-2)",
        values: buckets.value.map((b) => b.chibi_requests),
    },
    {
        id: "openjtalk",
        label: "Open JTalk",
        color: "var(--chart-3)",
        values: buckets.value.map((b) => b.openjtalk_requests),
        dashed: true,
    },
]);

const latencySeries = computed<ChartSeries[]>(() => [
    {
        id: "p95",
        label: "P95",
        color: "var(--chart-1)",
        values: buckets.value.map((b) => b.p95_ms),
    },
    {
        id: "p50",
        label: "P50",
        color: "var(--chart-2)",
        values: buckets.value.map((b) => b.p50_ms),
        dashed: true,
    },
]);

const overviewPending = computed(() => baseTask.loading.value && envelope.value === null);
const activityPending = computed(() => baseTask.loading.value && activity.value === null);
const seriesPending = computed(() => rangeTask.loading.value && series.value === null);
const guildsPending = computed(() => rangeTask.loading.value && guilds.value === null);
</script>

<template>
    <AdminPanel
        id="usage"
        title="Usage"
        :loading="baseTask.loading.value || rangeTask.loading.value"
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
            :description="errorMessage"
            class="mb-6"
        />

        <StatGrid :cols="4">
            <StatCard
                label="Guilds"
                :value="ov ? formatNumber(ov.total_guilds) : '-'"
                :detail="
                    ov
                        ? `${formatNumber(ov.store.configured_guilds)} configured · ${formatNumber(ov.active_guilds_7d)} active (7d)`
                        : undefined
                "
            />
            <StatCard
                label="Voice prefs"
                :value="ov ? formatNumber(ov.store.total_user_prefs) : '-'"
                :detail="
                    ov
                        ? `${formatNumber(ov.store.manual_user_prefs)} manual · ${formatNumber(ov.store.auto_user_prefs)} auto`
                        : undefined
                "
            />
            <StatCard
                label="Dictionary"
                :value="ov ? formatNumber(ov.store.total_dict_entries) : '-'"
                :detail="ov ? `${formatNumber(ov.store.dict_guilds)} guilds` : undefined"
            />
            <StatCard
                label="Cache hit (7d)"
                :value="ov ? formatPercent(ov.telemetry.last_7d.cache_hit_rate) : '-'"
                :detail="cacheHit7dDetail"
            />
        </StatGrid>

        <div class="mt-6">
            <ActivityHeatmap :activity="activity" :loading="activityPending" />
        </div>

        <div class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-2">
            <LineChart
                title="Requests by engine"
                subtitle="UTC"
                :labels="chartLabels"
                :series="providerVolumeSeries"
                :loading="seriesPending"
            />
            <LineChart
                title="Synthesis latency"
                subtitle="UTC"
                :labels="chartLabels"
                :series="latencySeries"
                unit="ms"
                :loading="seriesPending"
            />
        </div>

        <AdminUsageBreakdownsSection :overview="ov" :pending="overviewPending" />

        <AdminUsageGuildsTable :guilds="guilds?.guilds ?? []" :pending="guildsPending" />
    </AdminPanel>
</template>
