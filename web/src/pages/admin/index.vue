<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import AdminShell from "../../components/AdminShell.vue";
import BarDistribution, { type DistributionSegment } from "../../components/BarDistribution.vue";
import LineChart, { type ChartSeries } from "../../components/LineChart.vue";
import StatCard from "../../components/StatCard.vue";
import type { OverviewEnvelope, OwnerProfile } from "../../types/dashboard";
import type { RailwayCostSnapshot } from "../../types/railway";
import type { AdminTimeSeriesResponse } from "../../types/voicett";
import {
    formatBytes,
    formatDateTime,
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatShortTime,
    formatTierLabel,
    formatUsd,
} from "../../utils/format";

const props = defineProps<{
    owner: OwnerProfile;
    initialOverview: OverviewEnvelope;
    initialSeries: AdminTimeSeriesResponse | null;
    initialRailway: RailwayCostSnapshot;
}>();

const envelope = ref<OverviewEnvelope>(props.initialOverview);
const series = ref<AdminTimeSeriesResponse | null>(props.initialSeries);
const railway = ref<RailwayCostSnapshot>(props.initialRailway);
const loading = ref(false);
const autoRefresh = ref(true);

let refreshTimer: ReturnType<typeof setInterval> | null = null;

async function refreshAll(): Promise<void> {
    if (loading.value) {
        return;
    }
    loading.value = true;
    try {
        const [ovRes, tsRes, rwRes] = await Promise.all([
            fetch("/api/admin/overview"),
            fetch("/api/admin/timeseries?range=24h"),
            fetch("/api/admin/railway?range=24h"),
        ]);
        if (ovRes.ok) {
            envelope.value = (await ovRes.json()) as OverviewEnvelope;
        }
        if (tsRes.ok) {
            series.value = (await tsRes.json()) as AdminTimeSeriesResponse;
        }
        if (rwRes.ok) {
            railway.value = (await rwRes.json()) as RailwayCostSnapshot;
        }
    } finally {
        loading.value = false;
    }
}

onMounted(() => {
    refreshTimer = setInterval(() => {
        if (autoRefresh.value) {
            void refreshAll();
        }
    }, 30_000);
});

onBeforeUnmount(() => {
    if (refreshTimer !== null) {
        clearInterval(refreshTimer);
        refreshTimer = null;
    }
});

const ov = computed(() => envelope.value.overview);
const rt = computed(() => ov.value?.telemetry.runtime ?? null);
const tierInfo = computed(() => formatTierLabel(rt.value?.residency.tier ?? ""));

const chartLabels = computed(() =>
    (series.value?.buckets ?? []).map((b) => formatShortTime(b.window_start, "24h")),
);

const requestChartSeries = computed<ChartSeries[]>(() => [
    {
        id: "requests",
        label: "リクエスト",
        color: "#6366f1",
        values: (series.value?.buckets ?? []).map((b) => b.requests),
        fill: true,
    },
    {
        id: "cache_hits",
        label: "キャッシュヒット",
        color: "#10b981",
        values: (series.value?.buckets ?? []).map((b) => b.cache_hits),
    },
    {
        id: "errors",
        label: "エラー",
        color: "#f43f5e",
        values: (series.value?.buckets ?? []).map((b) => b.errors),
    },
]);

const rssChartSeries = computed<ChartSeries[]>(() => [
    {
        id: "parent",
        label: "本体 Go (MB)",
        color: "#0ea5e9",
        values: (series.value?.buckets ?? []).map((b) => b.peak_parent_rss_mb),
    },
    {
        id: "vv",
        label: "VOICEVOX (MB)",
        color: "#8b5cf6",
        values: (series.value?.buckets ?? []).map((b) => b.peak_voicevox_rss_mb),
    },
    {
        id: "ojt",
        label: "Open JTalk (MB)",
        color: "#f59e0b",
        values: (series.value?.buckets ?? []).map((b) => b.peak_ojt_rss_mb),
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
            label: `Main LFU (${formatNumber(cache.main_entries)} 件)`,
            value: cache.main_bytes,
            displayValue: formatBytes(cache.main_bytes),
            colorClass: "bg-indigo-500",
        },
        {
            id: "window",
            label: `Window LRU (${formatNumber(cache.window_entries)} 件)`,
            value: cache.window_bytes,
            displayValue: formatBytes(cache.window_bytes),
            colorClass: "bg-sky-400",
        },
        {
            id: "free",
            label: "空き容量",
            value: freeBytes,
            displayValue: formatBytes(freeBytes),
            colorClass: "bg-slate-300 dark:bg-slate-700",
        },
    ];
});
</script>

<template>
    <AdminShell
        :owner="props.owner"
        active-path="/admin"
        title="稼働状況"
        subtitle="voicett のリアルタイム稼働・メモリ常駐・アクティブ VC・キャッシュ状態を俯瞰します"
        :loading="loading"
        :show-auto-refresh="true"
        :auto-refresh="autoRefresh"
        :last-updated="formatDateTime(envelope.checked_at)"
        @refresh="refreshAll"
        @update:auto-refresh="autoRefresh = $event"
    >
        <UAlert
            v-if="!envelope.online || !ov"
            class="mb-6"
            color="error"
            variant="subtle"
            icon="i-lucide-wifi-off"
            title="voicett バックエンドへ接続できません"
            :description="
                envelope.error
                    ? `上流応答エラー: ${envelope.error}（Railway 側の再起動または設定を確認してください）`
                    : '現在 voicett API が応答していません。'
            "
        />

        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <StatCard
                label="Bot ステータス"
                :value="ov?.discord_connected ? 'オンライン' : envelope.online ? '待機中' : 'オフライン'"
                :subtext="
                    ov
                        ? `稼働時間 ${formatDurationSeconds(ov.uptime_seconds)} ・ API ${envelope.latency_ms}ms`
                        : `応答 ${envelope.latency_ms}ms`
                "
                icon="i-lucide-radio"
                :badge-label="ov?.discord_connected ? 'Discord 接続済' : '未接続'"
                :badge-color="ov?.discord_connected ? 'success' : 'error'"
            />

            <StatCard
                label="アクティブ VC"
                :value="ov ? `${ov.active_sessions.length} VC` : '-'"
                :subtext="
                    ov
                        ? `導入 ${formatNumber(ov.total_guilds)} ・ 24h稼働 ${formatNumber(ov.active_guilds_24h)} ・ 7d稼働 ${formatNumber(ov.active_guilds_7d)}`
                        : '取得待機中'
                "
                icon="i-lucide-headphones"
                :badge-label="tierInfo.label"
                :badge-color="tierInfo.color"
            />

            <StatCard
                label="24時間 読み上げリクエスト"
                :value="ov ? formatNumber(ov.telemetry.last_24h.requests) : '-'"
                :subtext="
                    ov
                        ? `ヒット率 ${formatPercent(ov.telemetry.last_24h.cache_hit_rate)} ・ P95 ${ov.telemetry.last_24h.p95_ms}ms ・ エラー ${ov.telemetry.last_24h.errors}`
                        : '-'
                "
                icon="i-lucide-zap"
                :badge-label="ov ? `RTF ${ov.telemetry.last_24h.rtf.toFixed(3)}` : undefined"
                badge-color="info"
            />

            <StatCard
                label="今月の Railway 見込みコスト"
                :value="railway.available ? formatUsd(railway.estimated_monthly_usd) : '未取得'"
                :subtext="
                    railway.available
                        ? `当月累計 ${formatUsd(railway.current_cycle_usd)} ${railway.volume ? `・ Vol ${railway.volume.current_size_mb}/${railway.volume.size_mb}MB` : ''}`
                        : railway.error ?? 'Railway API 未設定'
                "
                icon="i-lucide-coins"
                :badge-label="railway.latest_deployment?.status ?? (railway.configured ? '接続不可' : '未設定')"
                :badge-color="
                    railway.latest_deployment?.status === 'SUCCESS'
                        ? 'success'
                        : railway.configured
                          ? 'warning'
                          : 'neutral'
                "
            />
        </div>

        <div v-if="ov && rt" class="mt-6 grid grid-cols-1 gap-4 lg:grid-cols-3">
            <UCard class="lg:col-span-2">
                <div class="mb-4 flex items-center justify-between">
                    <div>
                        <h2 class="text-sm font-semibold">プロセス常駐 & メモリ状態</h2>
                        <p class="text-xs text-slate-500 dark:text-slate-400">
                            スリープ中ワーカーを起動せずに計測（GOMEMLIMIT 384MiB）
                        </p>
                    </div>
                    <UBadge
                        :color="rt.residency.single_engine_active ? 'info' : 'neutral'"
                        variant="subtle"
                        size="xs"
                    >
                        単一エンジン排他: {{ rt.residency.single_engine_active ? "ON" : "OFF" }}
                    </UBadge>
                </div>

                <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <div class="rounded-lg border border-slate-200 p-3.5 dark:border-slate-800">
                        <div class="flex items-center justify-between">
                            <span class="text-xs font-medium text-slate-500 dark:text-slate-400">本体 Go プロセス</span>
                            <UBadge color="success" variant="subtle" size="xs">稼働中</UBadge>
                        </div>
                        <p class="mt-2 text-xl font-bold tabular-nums">{{ rt.parent_rss_mb.toFixed(1) }} MB</p>
                        <p class="mt-1 text-xs text-slate-500 dark:text-slate-400">
                            子プロセス予算目安:
                            {{ rt.residency.child_budget_mb ? `${rt.residency.child_budget_mb} MB` : "自動" }}
                        </p>
                    </div>

                    <div class="rounded-lg border border-slate-200 p-3.5 dark:border-slate-800">
                        <div class="flex items-center justify-between">
                            <span class="text-xs font-medium text-slate-500 dark:text-slate-400">VOICEVOX ワーカー</span>
                            <UBadge
                                :color="rt.voicevox_running ? 'success' : 'neutral'"
                                variant="subtle"
                                size="xs"
                            >
                                {{ rt.voicevox_running ? "稼働中" : "スリープ" }}
                            </UBadge>
                        </div>
                        <p class="mt-2 text-xl font-bold tabular-nums">
                            {{ rt.voicevox_running ? `${rt.voicevox_rss_mb.toFixed(1)} MB` : "0.0 MB" }}
                        </p>
                        <p class="mt-1 text-xs text-slate-500 dark:text-slate-400">
                            スロット {{ rt.voicevox_loaded_slots }} / {{ rt.residency.policy.max_slots }} ・ 上限
                            {{ rt.residency.policy.max_rss_mb }} MB
                        </p>
                    </div>

                    <div class="rounded-lg border border-slate-200 p-3.5 dark:border-slate-800">
                        <div class="flex items-center justify-between">
                            <span class="text-xs font-medium text-slate-500 dark:text-slate-400">Open JTalk ワーカー</span>
                            <UBadge
                                :color="rt.ojt_running ? 'success' : 'neutral'"
                                variant="subtle"
                                size="xs"
                            >
                                {{ rt.ojt_running ? "稼働中" : "スリープ" }}
                            </UBadge>
                        </div>
                        <p class="mt-2 text-xl font-bold tabular-nums">
                            {{ rt.ojt_running ? `${rt.ojt_rss_mb.toFixed(1)} MB` : "0.0 MB" }}
                        </p>
                        <p class="mt-1 text-xs text-slate-500 dark:text-slate-400">
                            直近 2 分の VVM 利用数: {{ rt.residency.recent_vvms }}
                        </p>
                    </div>

                    <div class="rounded-lg border border-slate-200 p-3.5 dark:border-slate-800">
                        <div class="flex items-center justify-between">
                            <span class="text-xs font-medium text-slate-500 dark:text-slate-400">Chibi-TTS (mmap)</span>
                            <UBadge
                                :color="ov.chibi_loaded ? 'info' : 'neutral'"
                                variant="subtle"
                                size="xs"
                            >
                                {{ ov.chibi_loaded ? "ロード済" : "アンロード" }}
                            </UBadge>
                        </div>
                        <p class="mt-2 text-xl font-bold tabular-nums">
                            {{ ov.chibi_loaded ? "メモリ常駐中" : "待機中" }}
                        </p>
                        <p class="mt-1 text-xs text-slate-500 dark:text-slate-400">
                            現在ウィンドウ VVM 読込 {{ ov.telemetry.current_window.vvm_loads }} / 退避
                            {{ ov.telemetry.current_window.vvm_evictions }}
                        </p>
                    </div>
                </div>
            </UCard>

            <BarDistribution
                title="音声キャッシュ使用状況"
                :subtitle="`上限 ${formatBytes(ov.audio_cache_max_bytes)} ・ 合計 ${formatNumber(ov.store.audio_cache.total_entries)} / ${formatNumber(ov.store.audio_cache.max_entries)} 件`"
                :segments="cacheSegments"
            />
        </div>

        <div class="mt-6 grid grid-cols-1 gap-4 lg:grid-cols-2">
            <LineChart
                title="過去 24 時間 リクエスト推移"
                subtitle="1 時間ごとの合計リクエスト・キャッシュヒット・エラー数"
                :labels="chartLabels"
                :series="requestChartSeries"
                unit="件"
            />
            <LineChart
                title="過去 24 時間 ピークメモリ推移"
                subtitle="プロセス別ピーク RSS (MB)"
                :labels="chartLabels"
                :series="rssChartSeries"
                unit="MB"
            />
        </div>

        <UCard v-if="ov" class="mt-6">
            <div class="mb-4 flex items-center justify-between">
                <div>
                    <h2 class="text-sm font-semibold">アクティブ VC セッション</h2>
                    <p class="text-xs text-slate-500 dark:text-slate-400">
                        現在読み上げ接続中のボイスチャンネル一覧（メッセージ本文は一切保存・表示しません）
                    </p>
                </div>
                <UBadge color="primary" variant="subtle">{{ ov.active_sessions.length }} 接続中</UBadge>
            </div>

            <div
                v-if="ov.active_sessions.length === 0"
                class="rounded-lg border border-dashed border-slate-200 py-8 text-center text-sm text-slate-500 dark:border-slate-800 dark:text-slate-400"
            >
                現在アクティブなボイスチャンネル接続はありません（スリープ待機中）
            </div>

            <div v-else class="overflow-x-auto">
                <table class="w-full text-left text-sm">
                    <thead class="border-b border-slate-200 text-xs text-slate-500 dark:border-slate-800 dark:text-slate-400">
                        <tr>
                            <th class="pb-2.5 pr-4 font-medium">サーバー</th>
                            <th class="pb-2.5 pr-4 font-medium">参加人数</th>
                            <th class="pb-2.5 pr-4 font-medium">待機キュー</th>
                            <th class="pb-2.5 pr-4 font-medium">VC チャット自動読上げ</th>
                            <th class="pb-2.5 font-medium">接続時間</th>
                        </tr>
                    </thead>
                    <tbody class="divide-y divide-slate-100 dark:divide-slate-800/70">
                        <tr v-for="sess in ov.active_sessions" :key="sess.guild_id">
                            <td class="py-3 pr-4">
                                <div class="flex items-center gap-2.5">
                                    <img
                                        v-if="sess.guild_icon_url"
                                        :src="sess.guild_icon_url"
                                        :alt="sess.guild_name"
                                        class="h-7 w-7 rounded-full object-cover"
                                    />
                                    <div class="min-w-0">
                                        <p class="truncate font-medium">{{ sess.guild_name }}</p>
                                        <p class="font-mono text-xs text-slate-500">{{ sess.guild_id }}</p>
                                    </div>
                                </div>
                            </td>
                            <td class="py-3 pr-4 tabular-nums">{{ sess.member_count }} 人</td>
                            <td class="py-3 pr-4 tabular-nums">{{ sess.queue_depth }} 件</td>
                            <td class="py-3 pr-4">
                                <UBadge
                                    :color="sess.auto_read_vc_chat ? 'success' : 'neutral'"
                                    variant="subtle"
                                    size="xs"
                                >
                                    {{ sess.auto_read_vc_chat ? "有効" : "無効" }}
                                </UBadge>
                            </td>
                            <td class="py-3 tabular-nums">{{ formatDurationSeconds(sess.duration_seconds) }}</td>
                        </tr>
                    </tbody>
                </table>
            </div>
        </UCard>
    </AdminShell>
</template>
