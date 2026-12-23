<script setup lang="ts">
import type { Deferred } from "@void/vue";
import { computed, onBeforeUnmount, ref, watch } from "vue";
import ActivityHeatmap from "../../components/ActivityHeatmap.vue";
import AdminShell from "../../components/AdminShell.vue";
import BarDistribution, { type DistributionSegment } from "../../components/BarDistribution.vue";
import LineChart, { type ChartSeries } from "../../components/LineChart.vue";
import StatCard from "../../components/StatCard.vue";
import type { OverviewEnvelope, OwnerProfile } from "../../types/dashboard";
import type {
    AdminDailyActivityResponse,
    AdminGuildsResponse,
    AdminTimeSeriesResponse,
    TimeRange,
} from "../../types/voicett";
import { adminClientCache } from "../../utils/admin-cache";
import {
    formatAudioMs,
    formatClockTime,
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatProviderName,
    formatShortTime,
} from "../../utils/format";

const props = defineProps<{
    owner: OwnerProfile;
    initialOverview: Deferred<OverviewEnvelope>;
    initialSeries: Deferred<AdminTimeSeriesResponse | null>;
    initialGuilds: Deferred<AdminGuildsResponse | null>;
    initialActivity: Deferred<AdminDailyActivityResponse | null>;
}>();

const selectedRange = ref<TimeRange>("7d");
const envelope = ref<OverviewEnvelope | null>(
    props.initialOverview.value ?? adminClientCache.overview,
);
const series = ref<AdminTimeSeriesResponse | null>(
    props.initialSeries.value ?? adminClientCache.seriesByRange["7d"] ?? null,
);
const guilds = ref<AdminGuildsResponse | null>(
    props.initialGuilds.value ?? adminClientCache.guildsByRange["7d"] ?? null,
);
const activity = ref<AdminDailyActivityResponse | null>(
    props.initialActivity.value ?? adminClientCache.dailyActivity,
);
const searchQuery = ref("");
const sortBy = ref<"requests" | "vc_time" | "dict">("requests");
const loading = ref(false);

const ranges: TimeRange[] = ["24h", "7d", "30d"];

const sortOptions: Array<{ value: "requests" | "vc_time" | "dict"; label: string }> = [
    { value: "requests", label: "Requests" },
    { value: "vc_time", label: "VC time" },
    { value: "dict", label: "Dict" },
];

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
            adminClientCache.seriesByRange[val.range] = val;
            if (selectedRange.value === val.range) {
                series.value = val;
            }
        }
    },
    { immediate: true },
);

watch(
    () => props.initialGuilds.value,
    (val) => {
        if (val) {
            adminClientCache.guildsByRange[val.range] = val;
            if (selectedRange.value === val.range) {
                guilds.value = val;
            }
        }
    },
    { immediate: true },
);

watch(
    () => props.initialActivity.value,
    (val) => {
        if (val) {
            activity.value = val;
            adminClientCache.dailyActivity = val;
        }
    },
    { immediate: true },
);

let rangeController: AbortController | null = null;
let rangeSeq = 0;

onBeforeUnmount(() => {
    rangeController?.abort();
});

async function loadRange(range: TimeRange): Promise<void> {
    selectedRange.value = range;
    series.value = adminClientCache.seriesByRange[range] ?? null;
    guilds.value = adminClientCache.guildsByRange[range] ?? null;

    rangeController?.abort();
    const controller = new AbortController();
    rangeController = controller;
    const seq = ++rangeSeq;
    loading.value = true;
    try {
        const [ovRes, tsRes, gRes, actRes] = await Promise.all([
            fetch("/api/admin/overview", { signal: controller.signal }),
            fetch(`/api/admin/timeseries?range=${range}`, { signal: controller.signal }),
            fetch(`/api/admin/guilds?range=${range}&limit=100`, { signal: controller.signal }),
            fetch("/api/admin/activity?days=365", { signal: controller.signal }),
        ]);
        if (controller.signal.aborted || seq !== rangeSeq) {
            return;
        }
        if (ovRes.ok) {
            const data = (await ovRes.json()) as OverviewEnvelope;
            if (!controller.signal.aborted && seq === rangeSeq) {
                envelope.value = data;
                adminClientCache.overview = data;
            }
        }
        if (tsRes.ok) {
            const data = (await tsRes.json()) as AdminTimeSeriesResponse;
            if (!controller.signal.aborted && seq === rangeSeq) {
                adminClientCache.seriesByRange[range] = data;
                if (selectedRange.value === range) {
                    series.value = data;
                }
            }
        }
        if (gRes.ok) {
            const data = (await gRes.json()) as AdminGuildsResponse;
            if (!controller.signal.aborted && seq === rangeSeq) {
                adminClientCache.guildsByRange[range] = data;
                if (selectedRange.value === range) {
                    guilds.value = data;
                }
            }
        }
        if (actRes.ok) {
            const data = (await actRes.json()) as AdminDailyActivityResponse;
            if (!controller.signal.aborted && seq === rangeSeq) {
                activity.value = data;
                adminClientCache.dailyActivity = data;
            }
        }
    } catch {
        // Ignore AbortError when switching ranges rapidly.
    } finally {
        if (seq === rangeSeq) {
            loading.value = false;
        }
    }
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

const guildDefaultProviderSegments = computed<DistributionSegment[]>(() => {
    const map = ov.value?.store.guild_default_providers ?? {};
    return [
        {
            id: "voicevox",
            label: "VOICEVOX",
            value: map.voicevox ?? 0,
            displayValue: formatNumber(map.voicevox ?? 0),
            colorClass: "bg-neutral-950 dark:bg-white",
        },
        {
            id: "chibi",
            label: "Chibi-TTS",
            value: map.chibi ?? 0,
            displayValue: formatNumber(map.chibi ?? 0),
            colorClass: "bg-neutral-500 dark:bg-neutral-400",
        },
        {
            id: "openjtalk",
            label: "Open JTalk",
            value: map.openjtalk ?? 0,
            displayValue: formatNumber(map.openjtalk ?? 0),
            colorClass: "bg-neutral-300 dark:bg-neutral-700",
        },
    ];
});

const userPrefProviderSegments = computed<DistributionSegment[]>(() => {
    const map = ov.value?.store.user_pref_providers ?? {};
    return [
        {
            id: "voicevox",
            label: "VOICEVOX",
            value: map.voicevox ?? 0,
            displayValue: formatNumber(map.voicevox ?? 0),
            colorClass: "bg-neutral-950 dark:bg-white",
        },
        {
            id: "chibi",
            label: "Chibi-TTS",
            value: map.chibi ?? 0,
            displayValue: formatNumber(map.chibi ?? 0),
            colorClass: "bg-neutral-500 dark:bg-neutral-400",
        },
        {
            id: "openjtalk",
            label: "Open JTalk",
            value: map.openjtalk ?? 0,
            displayValue: formatNumber(map.openjtalk ?? 0),
            colorClass: "bg-neutral-300 dark:bg-neutral-700",
        },
    ];
});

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

const filteredGuilds = computed(() => {
    const list = [...(guilds.value?.guilds ?? [])];
    const q = searchQuery.value.trim().toLowerCase();
    const matched = q
        ? list.filter((g) => g.name.toLowerCase().includes(q) || g.guild_id.includes(q))
        : list;
    matched.sort((a, b) => {
        if (sortBy.value === "vc_time") {
            return b.active_vc_seconds - a.active_vc_seconds || b.requests - a.requests;
        }
        if (sortBy.value === "dict") {
            return b.dict_count - a.dict_count || b.requests - a.requests;
        }
        return b.requests - a.requests || b.active_vc_seconds - a.active_vc_seconds;
    });
    return matched;
});

const seriesPending = computed(() => props.initialSeries.loading && series.value === null);
const activityPending = computed(() => props.initialActivity.loading && activity.value === null);
const overviewPending = computed(() => props.initialOverview.loading && envelope.value === null);
const guildsPending = computed(() => props.initialGuilds.loading && guilds.value === null);
</script>

<template>
    <AdminShell
        :owner="props.owner"
        active-path="/admin/usage"
        title="Usage"
        :loading="loading || overviewPending"
        :last-updated="formatClockTime(guilds?.timestamp ?? envelope?.checked_at)"
        @refresh="loadRange(selectedRange)"
    >
        <template #controls>
            <div
                role="group"
                aria-label="Time range"
                class="inline-flex h-8 items-center rounded-lg border border-neutral-200 bg-white p-0.5 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <button
                    v-for="r in ranges"
                    :key="r"
                    type="button"
                    class="h-full rounded-md px-2.5 text-[13px] font-medium tabular-nums transition-colors duration-150"
                    :class="
                        selectedRange === r
                            ? 'bg-neutral-950 text-white dark:bg-white dark:text-neutral-950'
                            : 'text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white'
                    "
                    @click="loadRange(r)"
                >
                    {{ r }}
                </button>
            </div>
        </template>

        <div
            class="grid grid-cols-1 gap-px overflow-hidden rounded-xl border border-neutral-200 bg-neutral-200 sm:grid-cols-2 lg:grid-cols-4 dark:border-neutral-800 dark:bg-neutral-800"
        >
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
        </div>

        <div class="mt-6">
            <ActivityHeatmap
                :activity="activity"
                :loading="activityPending"
            />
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
            <BarDistribution
                title="Guild defaults"
                :segments="guildDefaultProviderSegments"
            />
            <BarDistribution
                title="User preferences"
                :segments="userPrefProviderSegments"
            />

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
                    class="flex flex-1 items-center justify-center py-6 text-[13px] text-neutral-500 dark:text-neutral-400"
                >
                    No data.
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
                        <div class="h-1.5 w-full overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900">
                            <div
                                class="h-full rounded-full bg-neutral-950 transition-[width] duration-200 dark:bg-white"
                                :style="{ width: `${(item.ratio * 100).toFixed(1)}%` }"
                            />
                        </div>
                    </div>
                </div>
            </section>
        </div>

        <div
            v-else-if="overviewPending"
            class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-3"
            aria-hidden="true"
        >
            <div class="h-44 animate-pulse rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950" />
            <div class="h-44 animate-pulse rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950" />
            <div class="h-44 animate-pulse rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950" />
        </div>

        <section
            v-if="ov"
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <h2 class="mb-4 text-[14px] font-semibold text-neutral-950 dark:text-white">
                Top voices
            </h2>

            <div
                v-if="ov.store.popular_voices.length === 0"
                class="py-6 text-center text-[13px] text-neutral-500 dark:text-neutral-400"
            >
                No voice preferences yet.
            </div>

            <ol
                v-else
                class="grid grid-cols-1 gap-x-10 md:grid-cols-2"
            >
                <li
                    v-for="(v, idx) in ov.store.popular_voices"
                    :key="`${v.provider}-${v.style_id ?? v.voice_id}-${idx}`"
                    class="flex items-center justify-between gap-4 border-b border-neutral-100 py-2.5 last:border-b-0 md:[&:nth-last-child(-n+2)]:border-b-0 dark:border-neutral-900"
                >
                    <div class="flex min-w-0 items-baseline gap-3">
                        <span class="w-5 shrink-0 text-[13px] text-neutral-400 tabular-nums dark:text-neutral-500">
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

                    <span
                        class="shrink-0 text-[13px] tabular-nums"
                        :title="`${v.manual_count} manual, ${v.auto_count} auto`"
                    >
                        <span class="font-medium text-neutral-950 dark:text-white">
                            {{ formatNumber(v.user_count) }}
                        </span>
                        <span class="ml-1.5 text-neutral-500 dark:text-neutral-400">
                            {{ v.manual_count }}/{{ v.auto_count }}
                        </span>
                    </span>
                </li>
            </ol>
        </section>

        <section
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Guilds
                </h2>

                <div class="flex flex-wrap items-center gap-2">
                    <div class="relative">
                        <UIcon
                            name="i-ph-magnifying-glass"
                            class="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-neutral-400"
                        />
                        <input
                            v-model="searchQuery"
                            type="search"
                            placeholder="Filter name or ID"
                            aria-label="Filter guilds by name or ID"
                            class="h-8 w-44 rounded-lg border border-neutral-200 bg-transparent pl-8 pr-2.5 text-[13px] text-neutral-950 placeholder:text-neutral-400 focus:border-neutral-400 focus:outline-none sm:w-52 dark:border-neutral-800 dark:text-white dark:placeholder:text-neutral-500 dark:focus:border-neutral-600"
                        >
                    </div>

                    <div
                        role="group"
                        aria-label="Sort guilds"
                        class="inline-flex h-8 items-center rounded-lg border border-neutral-200 p-0.5 dark:border-neutral-800"
                    >
                        <button
                            v-for="opt in sortOptions"
                            :key="opt.value"
                            type="button"
                            class="h-full rounded-md px-2.5 text-[13px] font-medium transition-colors duration-150"
                            :class="
                                sortBy === opt.value
                                    ? 'bg-neutral-950 text-white dark:bg-white dark:text-neutral-950'
                                    : 'text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white'
                            "
                            @click="sortBy = opt.value"
                        >
                            {{ opt.label }}
                        </button>
                    </div>
                </div>
            </div>

            <div
                v-if="guildsPending"
                class="h-32 animate-pulse rounded-lg bg-neutral-100 dark:bg-neutral-900"
                aria-hidden="true"
            />

            <div
                v-else-if="filteredGuilds.length === 0"
                class="py-8 text-center text-[13px] text-neutral-500 dark:text-neutral-400"
            >
                No matching guilds.
            </div>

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
                        <tr v-for="g in filteredGuilds" :key="g.guild_id">
                            <td class="py-3 pr-4">
                                <div class="flex items-center gap-2.5">
                                    <img
                                        v-if="g.icon_url"
                                        :src="g.icon_url"
                                        :alt="g.name"
                                        class="h-6 w-6 shrink-0 rounded-full object-cover ring-1 ring-neutral-200 dark:ring-neutral-800"
                                    />
                                    <div class="min-w-0">
                                        <div class="flex items-center gap-1.5">
                                            <span class="max-w-44 truncate font-medium text-neutral-950 dark:text-white">
                                                {{ g.name }}
                                            </span>
                                            <span
                                                v-if="g.active_vc"
                                                title="Active voice session"
                                                class="h-1.5 w-1.5 shrink-0 rounded-full bg-emerald-500"
                                            />
                                        </div>
                                        <p class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                                            {{ g.guild_id }}
                                        </p>
                                    </div>
                                </div>
                            </td>
                            <td class="whitespace-nowrap py-3 pr-4 text-[13px] text-neutral-600 dark:text-neutral-300">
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
                            <td class="whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 dark:text-neutral-300">
                                {{ formatPercent(g.cache_hit_rate) }}
                            </td>
                            <td class="whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 dark:text-neutral-300">
                                {{ formatAudioMs(g.audio_ms_sum) }}
                            </td>
                            <td class="whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 dark:text-neutral-300">
                                {{ formatDurationSeconds(g.active_vc_seconds) }}
                            </td>
                            <td class="whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 dark:text-neutral-300">
                                {{ formatNumber(g.dict_count) }} / {{ formatNumber(g.user_pref_count) }}
                            </td>
                            <td class="whitespace-nowrap py-3 text-right text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                                {{ g.last_active_day || "-" }}
                            </td>
                        </tr>
                    </tbody>
                </table>
            </div>
        </section>
    </AdminShell>
</template>
