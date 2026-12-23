<script setup lang="ts">
import type { DistributionSegment } from "~/components/BarDistribution.vue";
import type { ChartSeries } from "~/components/LineChart.vue";
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";
import type { OverviewEnvelope } from "~~/shared/types/dashboard";
import type {
    AdminDailyActivityResponse,
    AdminGuildsResponse,
    AdminTimeSeriesResponse,
    TimeRange,
} from "~~/shared/types/voicett";
import {
    formatAudioMs,
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatProviderName,
    formatShortTime,
} from "~~/shared/utils/format";

definePageMeta({
    layout: "admin",
    auth: "user",
});

useHead({
    title: "Usage - voicett",
});

type GuildSort = "requests" | "vc_time" | "dict";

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
const searchQuery = ref("");
const sortBy = ref<GuildSort>("requests");
const errorMessage = ref<string | null>(null);

const rangeOptions: readonly SegmentedOption<TimeRange>[] = [
    { value: "24h", label: "24h" },
    { value: "7d", label: "7d" },
    { value: "30d", label: "30d" },
];

const sortOptions: readonly SegmentedOption<GuildSort>[] = [
    { value: "requests", label: "Requests" },
    { value: "vc_time", label: "VC time" },
    { value: "dict", label: "Dict" },
];

const reqFetch = useRequestFetch();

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

const envelope = ref<OverviewEnvelope | null>(
    initialData.value?.overview ?? adminClientCache.getOverview(),
);
const series = ref<AdminTimeSeriesResponse | null>(
    initialData.value?.series ?? adminClientCache.getSeries("7d"),
);
const guilds = ref<AdminGuildsResponse | null>(
    initialData.value?.guilds ?? adminClientCache.getGuilds("7d"),
);
const activity = ref<AdminDailyActivityResponse | null>(
    initialData.value?.activity ?? adminClientCache.getDailyActivity(),
);

if (import.meta.client) {
    if (initialData.value?.overview && !adminClientCache.isOverviewFresh(OVERVIEW_CACHE_TTL_MS)) {
        adminClientCache.setOverview(initialData.value.overview);
    }
    if (initialData.value?.series && !adminClientCache.isSeriesFresh("7d", RANGE_CACHE_TTL_MS)) {
        adminClientCache.setSeries("7d", initialData.value.series);
    }
    if (initialData.value?.guilds && !adminClientCache.isGuildsFresh("7d", RANGE_CACHE_TTL_MS)) {
        adminClientCache.setGuilds("7d", initialData.value.guilds);
    }
    if (
        initialData.value?.activity &&
        !adminClientCache.isDailyActivityFresh(ACTIVITY_CACHE_TTL_MS)
    ) {
        adminClientCache.setDailyActivity(initialData.value.activity);
    }
}

// Keep base metadata/activity fetches independent from range toggles so switching 24h/7d/30d
// never aborts an in-flight overview or 365d activity request.
const baseTask = useAbortableTask();
const rangeTask = useAbortableTask();

function handleAuthFailure(res: Response): boolean {
    if (res.status === 401 || res.status === 403) {
        window.location.href = "/login";
        return true;
    }
    return false;
}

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

function buildProviderSegments(map: Record<string, number> | undefined): DistributionSegment[] {
    const counts = map ?? {};
    return [
        {
            id: "voicevox",
            label: "VOICEVOX",
            value: counts.voicevox ?? 0,
            displayValue: formatNumber(counts.voicevox ?? 0),
            colorClass: "bg-neutral-950 dark:bg-white",
        },
        {
            id: "chibi",
            label: "Chibi-TTS",
            value: counts.chibi ?? 0,
            displayValue: formatNumber(counts.chibi ?? 0),
            colorClass: "bg-neutral-500 dark:bg-neutral-400",
        },
        {
            id: "openjtalk",
            label: "Open JTalk",
            value: counts.openjtalk ?? 0,
            displayValue: formatNumber(counts.openjtalk ?? 0),
            colorClass: "bg-neutral-300 dark:bg-neutral-700",
        },
    ];
}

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

const guildDefaultProviderSegments = computed<DistributionSegment[]>(() =>
    buildProviderSegments(ov.value?.store.guild_default_providers),
);

const userPrefProviderSegments = computed<DistributionSegment[]>(() =>
    buildProviderSegments(ov.value?.store.user_pref_providers),
);

const adoptionRates = computed(() => {
    const st = ov.value?.store;
    if (!st || st.configured_guilds <= 0) {
        return [];
    }
    const base = st.configured_guilds;
    return [
        {
            label: "Auto-read VC chat",
            count: st.auto_read_tiv_guilds,
            ratio: st.auto_read_tiv_guilds / base,
        },
        {
            label: "Member dict edits",
            count: st.allow_member_dict_guilds,
            ratio: st.allow_member_dict_guilds / base,
        },
        {
            label: "Auto-assign voice",
            count: st.auto_assign_guilds,
            ratio: st.auto_assign_guilds / base,
        },
        {
            label: "VC members only",
            count: st.read_vc_members_only_guilds,
            ratio: st.read_vc_members_only_guilds / base,
        },
    ];
});

const sortedGuilds = computed(() => {
    const list = [...(guilds.value?.guilds ?? [])];
    list.sort((a, b) => {
        if (sortBy.value === "vc_time") {
            return b.active_vc_seconds - a.active_vc_seconds || b.requests - a.requests;
        }
        if (sortBy.value === "dict") {
            return b.dict_count - a.dict_count || b.requests - a.requests;
        }
        return b.requests - a.requests || b.active_vc_seconds - a.active_vc_seconds;
    });
    return list;
});

const filteredGuilds = computed(() => {
    const q = searchQuery.value.trim().toLowerCase();
    if (!q) {
        return sortedGuilds.value;
    }
    return sortedGuilds.value.filter(
        (g) => g.name.toLowerCase().includes(q) || g.guild_id.includes(q),
    );
});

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
                :labels="chartLabels"
                :series="providerVolumeSeries"
                :loading="seriesPending"
            />
            <LineChart
                title="Synthesis latency"
                :labels="chartLabels"
                :series="latencySeries"
                unit="ms"
                :loading="seriesPending"
            />
        </div>

        <div v-if="ov" class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-3">
            <BarDistribution title="Guild defaults" :segments="guildDefaultProviderSegments" />
            <BarDistribution title="User preferences" :segments="userPrefProviderSegments" />

            <section
                class="flex flex-col rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <div class="mb-4 flex items-baseline justify-between gap-2">
                    <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                        Feature adoption
                    </h2>
                    <span class="text-[13px] text-neutral-500 tabular-nums dark:text-neutral-400">
                        {{ formatNumber(ov.store.configured_guilds) }} guilds
                    </span>
                </div>

                <div
                    v-if="adoptionRates.length === 0"
                    class="flex flex-1 items-center justify-center py-6"
                >
                    <UEmpty
                        variant="naked"
                        description="No data."
                        :ui="{
                            root: 'p-0',
                            description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                        }"
                    />
                </div>

                <div v-else class="space-y-3.5">
                    <div v-for="item in adoptionRates" :key="item.label">
                        <div class="mb-1.5 flex items-baseline justify-between gap-2 text-[13px]">
                            <span class="text-neutral-700 dark:text-neutral-300">
                                {{ item.label }}
                            </span>
                            <span class="tabular-nums">
                                <span class="font-medium text-neutral-950 dark:text-white">
                                    {{ formatPercent(item.ratio, 0) }}
                                </span>
                                <span class="ml-1.5 text-neutral-500 dark:text-neutral-400">
                                    {{ item.count }}
                                </span>
                            </span>
                        </div>
                        <UProgress
                            :model-value="Math.round(item.ratio * 1000) / 10"
                            :max="100"
                            color="neutral"
                            size="sm"
                            :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                        />
                    </div>
                </div>
            </section>
        </div>

        <div
            v-else-if="overviewPending"
            class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-3"
            aria-hidden="true"
        >
            <USkeleton class="h-44 rounded-xl" />
            <USkeleton class="h-44 rounded-xl" />
            <USkeleton class="h-44 rounded-xl" />
        </div>

        <section
            v-if="ov"
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <h2 class="mb-4 text-[14px] font-semibold text-neutral-950 dark:text-white">
                Top voices
            </h2>

            <UEmpty
                v-if="ov.store.popular_voices.length === 0"
                variant="naked"
                description="No voice preferences yet."
                :ui="{
                    root: 'py-6',
                    description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                }"
            />

            <ol v-else class="grid grid-cols-1 gap-x-10 md:grid-cols-2">
                <li
                    v-for="(v, idx) in ov.store.popular_voices"
                    :key="`${v.provider}-${v.style_id ?? v.voice_id}-${idx}`"
                    class="flex items-center justify-between gap-4 border-b border-neutral-100 py-2.5 last:border-b-0 md:[&:nth-last-child(-n+2)]:border-b-0 dark:border-neutral-900"
                >
                    <div class="flex min-w-0 items-baseline gap-3">
                        <span
                            class="w-5 shrink-0 text-[13px] text-neutral-400 tabular-nums dark:text-neutral-500"
                        >
                            {{ idx + 1 }}
                        </span>
                        <span
                            class="truncate text-[14px] font-medium text-neutral-950 dark:text-white"
                            :title="v.label"
                        >
                            {{ v.label }}
                        </span>
                        <span class="shrink-0 text-[13px] text-neutral-500 dark:text-neutral-400">
                            {{ formatProviderName(v.provider) }}
                        </span>
                    </div>

                    <UTooltip :text="`${v.manual_count} manual, ${v.auto_count} auto`">
                        <span class="shrink-0 text-[13px] tabular-nums">
                            <span class="font-medium text-neutral-950 dark:text-white">
                                {{ formatNumber(v.user_count) }}
                            </span>
                            <span class="ml-1.5 text-neutral-500 dark:text-neutral-400">
                                {{ v.manual_count }}/{{ v.auto_count }}
                            </span>
                        </span>
                    </UTooltip>
                </li>
            </ol>
        </section>

        <section
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">Guilds</h2>

                <div class="flex flex-wrap items-center gap-2">
                    <UInput
                        v-model="searchQuery"
                        type="search"
                        icon="i-ph-magnifying-glass"
                        placeholder="Filter name or ID"
                        aria-label="Filter guilds by name or ID"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        class="w-44 sm:w-52"
                    />

                    <SegmentedControl
                        v-model="sortBy"
                        :options="sortOptions"
                        label="Sort guilds"
                    />
                </div>
            </div>

            <USkeleton v-if="guildsPending" class="h-32 w-full rounded-lg" aria-hidden="true" />

            <UEmpty
                v-else-if="filteredGuilds.length === 0"
                variant="naked"
                description="No matching guilds."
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
                            <th class="pb-2.5 pr-4 font-medium">Engine</th>
                            <th class="pb-2.5 pr-4 text-right font-medium">Requests</th>
                            <th class="pb-2.5 pr-4 text-right font-medium">Cache</th>
                            <th class="pb-2.5 pr-4 text-right font-medium">Audio</th>
                            <th class="pb-2.5 pr-4 text-right font-medium">VC time</th>
                            <th class="pb-2.5 pr-4 text-right font-medium">Dict / Prefs</th>
                            <th class="pb-2.5 text-right font-medium">Last active</th>
                        </tr>
                    </thead>
                    <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <tr
                            v-for="g in filteredGuilds"
                            :key="g.guild_id"
                            class="[content-visibility:auto] [contain-intrinsic-size:auto_56px]"
                        >
                            <td class="py-3 pr-4">
                                <div class="flex items-center gap-2.5">
                                    <UAvatar
                                        :src="g.icon_url"
                                        :alt="g.name"
                                        size="xs"
                                        loading="lazy"
                                        decoding="async"
                                        class="shrink-0 ring-1 ring-neutral-200 dark:ring-neutral-800"
                                    />
                                    <div class="min-w-0">
                                        <div class="flex items-center gap-1.5">
                                            <span
                                                class="max-w-44 truncate font-medium text-neutral-950 dark:text-white"
                                            >
                                                {{ g.name }}
                                            </span>
                                            <UTooltip v-if="g.active_vc" text="Active voice session">
                                                <span
                                                    class="h-1.5 w-1.5 shrink-0 rounded-full bg-emerald-500"
                                                />
                                            </UTooltip>
                                        </div>
                                        <p
                                            class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                                        >
                                            {{ g.guild_id }}
                                        </p>
                                    </div>
                                </div>
                            </td>
                            <td
                                class="whitespace-nowrap py-3 pr-4 text-[13px] text-neutral-600 dark:text-neutral-300"
                            >
                                {{ formatProviderName(g.default_provider) }}
                            </td>
                            <td class="whitespace-nowrap py-3 pr-4 text-right tabular-nums">
                                <span class="font-medium text-neutral-950 dark:text-white">
                                    {{ formatNumber(g.requests) }}
                                </span>
                                <span
                                    v-if="g.errors > 0"
                                    class="ml-1.5 text-[13px] text-rose-600 dark:text-rose-400"
                                >
                                    {{ g.errors }} err
                                </span>
                            </td>
                            <td
                                class="whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                {{ formatPercent(g.cache_hit_rate) }}
                            </td>
                            <td
                                class="whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                {{ formatAudioMs(g.audio_ms_sum) }}
                            </td>
                            <td
                                class="whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                {{ formatDurationSeconds(g.active_vc_seconds) }}
                            </td>
                            <td
                                class="whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                {{ formatNumber(g.dict_count) }} /
                                {{ formatNumber(g.user_pref_count) }}
                            </td>
                            <td
                                class="whitespace-nowrap py-3 text-right text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                {{ g.last_active_day || "-" }}
                            </td>
                        </tr>
                    </tbody>
                </table>
            </div>
        </section>
    </AdminPanel>
</template>
