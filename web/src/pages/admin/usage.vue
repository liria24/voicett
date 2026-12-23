<script setup lang="ts">
import { computed, ref } from "vue";
import AdminShell from "../../components/AdminShell.vue";
import BarDistribution, { type DistributionSegment } from "../../components/BarDistribution.vue";
import LineChart, { type ChartSeries } from "../../components/LineChart.vue";
import StatCard from "../../components/StatCard.vue";
import type { OverviewEnvelope, OwnerProfile } from "../../types/dashboard";
import type { AdminGuildsResponse, AdminTimeSeriesResponse, TimeRange } from "../../types/voicett";
import {
    formatAudioMs,
    formatDateTime,
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatProviderName,
    formatShortTime,
} from "../../utils/format";

const props = defineProps<{
    owner: OwnerProfile;
    initialOverview: OverviewEnvelope;
    initialSeries: AdminTimeSeriesResponse | null;
    initialGuilds: AdminGuildsResponse | null;
}>();

const selectedRange = ref<TimeRange>("7d");
const envelope = ref<OverviewEnvelope>(props.initialOverview);
const series = ref<AdminTimeSeriesResponse | null>(props.initialSeries);
const guilds = ref<AdminGuildsResponse | null>(props.initialGuilds);
const searchQuery = ref("");
const sortBy = ref<"requests" | "vc_time" | "dict">("requests");
const loading = ref(false);

const ranges: Array<{ value: TimeRange; label: string }> = [
    { value: "24h", label: "24時間" },
    { value: "7d", label: "7日間" },
    { value: "30d", label: "30日間" },
];

async function loadRange(range: TimeRange): Promise<void> {
    selectedRange.value = range;
    loading.value = true;
    try {
        const [ovRes, tsRes, gRes] = await Promise.all([
            fetch("/api/admin/overview"),
            fetch(`/api/admin/timeseries?range=${range}`),
            fetch(`/api/admin/guilds?range=${range}&limit=100`),
        ]);
        if (ovRes.ok) {
            envelope.value = (await ovRes.json()) as OverviewEnvelope;
        }
        if (tsRes.ok) {
            series.value = (await tsRes.json()) as AdminTimeSeriesResponse;
        }
        if (gRes.ok) {
            guilds.value = (await gRes.json()) as AdminGuildsResponse;
        }
    } finally {
        loading.value = false;
    }
}

const ov = computed(() => envelope.value.overview);
const buckets = computed(() => series.value?.buckets ?? []);

const chartLabels = computed(() =>
    buckets.value.map((b) => formatShortTime(b.window_start, selectedRange.value)),
);

const providerVolumeSeries = computed<ChartSeries[]>(() => [
    {
        id: "voicevox",
        label: "VOICEVOX",
        color: "#6366f1",
        values: buckets.value.map((b) => b.voicevox_requests),
        fill: true,
    },
    {
        id: "chibi",
        label: "Chibi-TTS",
        color: "#14b8a6",
        values: buckets.value.map((b) => b.chibi_requests),
    },
    {
        id: "openjtalk",
        label: "Open JTalk",
        color: "#f59e0b",
        values: buckets.value.map((b) => b.openjtalk_requests),
    },
]);

const latencySeries = computed<ChartSeries[]>(() => [
    {
        id: "p50",
        label: "P50 (ms)",
        color: "#10b981",
        values: buckets.value.map((b) => b.p50_ms),
    },
    {
        id: "p95",
        label: "P95 (ms)",
        color: "#f43f5e",
        values: buckets.value.map((b) => b.p95_ms),
    },
]);

const guildDefaultProviderSegments = computed<DistributionSegment[]>(() => {
    const map = ov.value?.store.guild_default_providers ?? {};
    return [
        {
            id: "voicevox",
            label: "VOICEVOX",
            value: map.voicevox ?? 0,
            displayValue: `${formatNumber(map.voicevox ?? 0)} サーバー`,
            colorClass: "bg-indigo-500",
        },
        {
            id: "chibi",
            label: "Chibi-TTS",
            value: map.chibi ?? 0,
            displayValue: `${formatNumber(map.chibi ?? 0)} サーバー`,
            colorClass: "bg-teal-500",
        },
        {
            id: "openjtalk",
            label: "Open JTalk",
            value: map.openjtalk ?? 0,
            displayValue: `${formatNumber(map.openjtalk ?? 0)} サーバー`,
            colorClass: "bg-amber-500",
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
            displayValue: `${formatNumber(map.voicevox ?? 0)} 件`,
            colorClass: "bg-indigo-500",
        },
        {
            id: "chibi",
            label: "Chibi-TTS",
            value: map.chibi ?? 0,
            displayValue: `${formatNumber(map.chibi ?? 0)} 件`,
            colorClass: "bg-teal-500",
        },
        {
            id: "openjtalk",
            label: "Open JTalk",
            value: map.openjtalk ?? 0,
            displayValue: `${formatNumber(map.openjtalk ?? 0)} 件`,
            colorClass: "bg-amber-500",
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
        { label: "VC テキスト自動読み上げ", count: st.auto_read_tiv_guilds, ratio: st.auto_read_tiv_guilds / base },
        { label: "メンバー辞書編集を許可", count: st.allow_member_dict_guilds, ratio: st.allow_member_dict_guilds / base },
        { label: "声の自動割り当て", count: st.auto_assign_guilds, ratio: st.auto_assign_guilds / base },
        { label: "VC 参加者のみ読み上げ", count: st.read_vc_members_only_guilds, ratio: st.read_vc_members_only_guilds / base },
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
</script>

<template>
    <AdminShell
        :owner="props.owner"
        active-path="/admin/usage"
        title="ユーザー運用状況"
        subtitle="エンジン利用比率・設定傾向・人気ボイス・サーバー別利用実績（会話内容は非保存）"
        :loading="loading"
        :last-updated="formatDateTime(guilds?.timestamp ?? envelope.checked_at)"
        @refresh="loadRange(selectedRange)"
    >
        <template #controls>
            <div class="inline-flex rounded-lg border border-slate-200 bg-white p-0.5 dark:border-slate-800 dark:bg-slate-900">
                <button
                    v-for="r in ranges"
                    :key="r.value"
                    type="button"
                    class="rounded-md px-3 py-1 text-xs font-medium transition-colors"
                    :class="
                        selectedRange === r.value
                            ? 'bg-indigo-600 text-white'
                            : 'text-slate-600 hover:text-slate-900 dark:text-slate-400 dark:hover:text-slate-100'
                    "
                    @click="loadRange(r.value)"
                >
                    {{ r.label }}
                </button>
            </div>
        </template>

        <div v-if="ov" class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <StatCard
                label="導入サーバー / 設定済"
                :value="`${formatNumber(ov.total_guilds)} / ${formatNumber(ov.store.configured_guilds)}`"
                :subtext="`直近7日アクティブ ${formatNumber(ov.active_guilds_7d)} サーバー`"
                icon="i-lucide-server"
            />
            <StatCard
                label="ユーザー声設定"
                :value="formatNumber(ov.store.total_user_prefs)"
                :subtext="`手動 ${formatNumber(ov.store.manual_user_prefs)} ・ 自動割当 ${formatNumber(ov.store.auto_user_prefs)}`"
                icon="i-lucide-mic"
            />
            <StatCard
                label="登録辞書ルール"
                :value="formatNumber(ov.store.total_dict_entries)"
                :subtext="`${formatNumber(ov.store.dict_guilds)} サーバーで利用`"
                icon="i-lucide-book-open"
            />
            <StatCard
                label="7日間 キャッシュ効率"
                :value="formatPercent(ov.telemetry.last_7d.cache_hit_rate)"
                :subtext="`リクエスト ${formatNumber(ov.telemetry.last_7d.requests)} ・ エラー ${formatNumber(ov.telemetry.last_7d.errors)}`"
                icon="i-lucide-database"
            />
        </div>

        <div class="mt-6 grid grid-cols-1 gap-4 lg:grid-cols-2">
            <LineChart
                :title="`エンジン別リクエスト推移 (${selectedRange})`"
                subtitle="VOICEVOX / Chibi-TTS / Open JTalk の利用推移"
                :labels="chartLabels"
                :series="providerVolumeSeries"
                unit="件"
            />
            <LineChart
                :title="`合成レイテンシ推移 (${selectedRange})`"
                subtitle="キャッシュミス時の P50 / P95 レイテンシ (ms)"
                :labels="chartLabels"
                :series="latencySeries"
                unit="ms"
            />
        </div>

        <div v-if="ov" class="mt-6 grid grid-cols-1 gap-4 lg:grid-cols-3">
            <BarDistribution
                title="サーバー既定エンジン分布"
                subtitle="guild_settings の既定プロバイダ設定"
                :segments="guildDefaultProviderSegments"
            />
            <BarDistribution
                title="ユーザー個別設定エンジン分布"
                subtitle="user_prefs のエンジン選択比率"
                :segments="userPrefProviderSegments"
            />
            <UCard>
                <div class="mb-3">
                    <h3 class="text-sm font-semibold">機能設定の採用率</h3>
                    <p class="text-xs text-slate-500 dark:text-slate-400">
                        設定済みサーバー ({{ formatNumber(ov.store.configured_guilds) }}) における有効割合
                    </p>
                </div>
                <div v-if="adoptionRates.length === 0" class="py-6 text-center text-xs text-slate-500">
                    集計データがありません
                </div>
                <div v-else class="space-y-3">
                    <div v-for="item in adoptionRates" :key="item.label">
                        <div class="mb-1 flex justify-between text-xs">
                            <span class="font-medium">{{ item.label }}</span>
                            <span class="tabular-nums text-slate-500">
                                {{ item.count }} ({{ formatPercent(item.ratio, 0) }})
                            </span>
                        </div>
                        <div class="h-2 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                            <div
                                class="h-full rounded-full bg-indigo-500"
                                :style="{ width: `${(item.ratio * 100).toFixed(1)}%` }"
                            />
                        </div>
                    </div>
                </div>
            </UCard>
        </div>

        <UCard v-if="ov" class="mt-6">
            <div class="mb-3">
                <h2 class="text-sm font-semibold">人気の声・スタイル Top 10</h2>
                <p class="text-xs text-slate-500 dark:text-slate-400">
                    ユーザー設定（手動・自動）の集計ランキング
                </p>
            </div>
            <div
                v-if="ov.store.popular_voices.length === 0"
                class="py-6 text-center text-xs text-slate-500"
            >
                声の設定データがありません
            </div>
            <div v-else class="grid grid-cols-1 gap-2.5 sm:grid-cols-2 lg:grid-cols-5">
                <div
                    v-for="(v, idx) in ov.store.popular_voices"
                    :key="`${v.provider}-${v.style_id ?? v.voice_id}-${idx}`"
                    class="rounded-lg border border-slate-200 p-3 dark:border-slate-800"
                >
                    <div class="flex items-center justify-between gap-2">
                        <UBadge color="neutral" variant="subtle" size="xs">#{{ idx + 1 }}</UBadge>
                        <UBadge color="primary" variant="subtle" size="xs">
                            {{ formatProviderName(v.provider) }}
                        </UBadge>
                    </div>
                    <p class="mt-2 truncate text-sm font-semibold" :title="v.label">{{ v.label }}</p>
                    <p class="mt-1 text-xs tabular-nums text-slate-500 dark:text-slate-400">
                        {{ formatNumber(v.user_count) }} 人（手動 {{ v.manual_count }} / 自動 {{ v.auto_count }}）
                    </p>
                </div>
            </div>
        </UCard>

        <UCard class="mt-6">
            <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
                <div>
                    <h2 class="text-sm font-semibold">サーバー別 運用ランキング ({{ selectedRange }})</h2>
                    <p class="text-xs text-slate-500 dark:text-slate-400">
                        リクエスト数・ヒット率・生成音声時間・VC 滞在時間・辞書件数
                    </p>
                </div>
                <div class="flex flex-wrap items-center gap-2">
                    <UInput
                        v-model="searchQuery"
                        size="sm"
                        icon="i-lucide-search"
                        placeholder="サーバー名 / ID で絞り込み"
                    />
                    <div class="inline-flex rounded-md border border-slate-200 p-0.5 text-xs dark:border-slate-800">
                        <button
                            type="button"
                            class="rounded px-2 py-1"
                            :class="sortBy === 'requests' ? 'bg-slate-200 font-medium dark:bg-slate-800' : ''"
                            @click="sortBy = 'requests'"
                        >
                            リクエスト順
                        </button>
                        <button
                            type="button"
                            class="rounded px-2 py-1"
                            :class="sortBy === 'vc_time' ? 'bg-slate-200 font-medium dark:bg-slate-800' : ''"
                            @click="sortBy = 'vc_time'"
                        >
                            VC 時間順
                        </button>
                        <button
                            type="button"
                            class="rounded px-2 py-1"
                            :class="sortBy === 'dict' ? 'bg-slate-200 font-medium dark:bg-slate-800' : ''"
                            @click="sortBy = 'dict'"
                        >
                            辞書順
                        </button>
                    </div>
                </div>
            </div>

            <div
                v-if="filteredGuilds.length === 0"
                class="rounded-lg border border-dashed border-slate-200 py-8 text-center text-sm text-slate-500 dark:border-slate-800"
            >
                該当するサーバーが見つかりません
            </div>

            <div v-else class="overflow-x-auto">
                <table class="w-full text-left text-sm">
                    <thead class="border-b border-slate-200 text-xs text-slate-500 dark:border-slate-800 dark:text-slate-400">
                        <tr>
                            <th class="pb-2.5 pr-4 font-medium">サーバー</th>
                            <th class="pb-2.5 pr-4 font-medium">既定エンジン</th>
                            <th class="pb-2.5 pr-4 font-medium">リクエスト</th>
                            <th class="pb-2.5 pr-4 font-medium">ヒット率</th>
                            <th class="pb-2.5 pr-4 font-medium">生成音声</th>
                            <th class="pb-2.5 pr-4 font-medium">VC 滞在</th>
                            <th class="pb-2.5 pr-4 font-medium">辞書 / 声設定</th>
                            <th class="pb-2.5 font-medium">最終利用日</th>
                        </tr>
                    </thead>
                    <tbody class="divide-y divide-slate-100 dark:divide-slate-800/70">
                        <tr v-for="g in filteredGuilds" :key="g.guild_id">
                            <td class="py-3 pr-4">
                                <div class="flex items-center gap-2.5">
                                    <img
                                        v-if="g.icon_url"
                                        :src="g.icon_url"
                                        :alt="g.name"
                                        class="h-7 w-7 rounded-full object-cover"
                                    />
                                    <div class="min-w-0">
                                        <div class="flex items-center gap-1.5">
                                            <p class="max-w-48 truncate font-medium">{{ g.name }}</p>
                                            <UBadge v-if="g.active_vc" color="success" variant="subtle" size="xs">
                                                接続中
                                            </UBadge>
                                        </div>
                                        <p class="font-mono text-xs text-slate-500">{{ g.guild_id }}</p>
                                    </div>
                                </div>
                            </td>
                            <td class="py-3 pr-4">
                                <UBadge color="neutral" variant="subtle" size="xs">
                                    {{ formatProviderName(g.default_provider) }}
                                </UBadge>
                            </td>
                            <td class="py-3 pr-4 tabular-nums">
                                <span class="font-semibold">{{ formatNumber(g.requests) }}</span>
                                <span v-if="g.errors > 0" class="ml-1 text-xs text-rose-500">
                                    (err {{ g.errors }})
                                </span>
                            </td>
                            <td class="py-3 pr-4 tabular-nums">{{ formatPercent(g.cache_hit_rate) }}</td>
                            <td class="py-3 pr-4 tabular-nums">{{ formatAudioMs(g.audio_ms_sum) }}</td>
                            <td class="py-3 pr-4 tabular-nums">{{ formatDurationSeconds(g.active_vc_seconds) }}</td>
                            <td class="py-3 pr-4 tabular-nums">
                                {{ formatNumber(g.dict_count) }} / {{ formatNumber(g.user_pref_count) }}
                            </td>
                            <td class="py-3 font-mono text-xs text-slate-500">
                                {{ g.last_active_day || "-" }}
                            </td>
                        </tr>
                    </tbody>
                </table>
            </div>
        </UCard>
    </AdminShell>
</template>
