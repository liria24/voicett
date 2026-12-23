<script setup lang="ts">
import { computed, ref } from "vue";
import AdminShell from "../../components/AdminShell.vue";
import LineChart, { type ChartSeries } from "../../components/LineChart.vue";
import StatCard from "../../components/StatCard.vue";
import type { OverviewEnvelope, OwnerProfile } from "../../types/dashboard";
import type { RailwayCostSnapshot } from "../../types/railway";
import type { AdminGuildsResponse } from "../../types/voicett";
import {
    formatDateTime,
    formatNumber,
    formatPercent,
    formatShortTime,
    formatUsd,
} from "../../utils/format";

const props = defineProps<{
    owner: OwnerProfile;
    initialRailway: RailwayCostSnapshot;
    initialOverview: OverviewEnvelope;
    initialGuilds30d: AdminGuildsResponse | null;
}>();

const selectedRange = ref<"24h" | "7d">("24h");
const railway = ref<RailwayCostSnapshot>(props.initialRailway);
const overview = ref<OverviewEnvelope>(props.initialOverview);
const guilds30d = ref<AdminGuildsResponse | null>(props.initialGuilds30d);
const loading = ref(false);

async function fetchCost(range: "24h" | "7d", forceRefresh = false): Promise<void> {
    selectedRange.value = range;
    loading.value = true;
    try {
        const res = await fetch(
            `/api/admin/railway?range=${range}&refresh=${forceRefresh ? "1" : "0"}`,
        );
        if (res.ok) {
            railway.value = (await res.json()) as RailwayCostSnapshot;
        }
    } finally {
        loading.value = false;
    }
}

const total30dStats = computed(() => {
    const list = guilds30d.value?.guilds ?? [];
    let reqs = 0;
    let vcSeconds = 0;
    for (const g of list) {
        reqs += g.requests;
        vcSeconds += g.active_vc_seconds;
    }
    return {
        requests: reqs,
        vcHours: vcSeconds / 3600,
    };
});

const costPer1kRequests = computed(() => {
    const reqs = total30dStats.value.requests;
    if (!railway.value.available || reqs <= 0) {
        return null;
    }
    return (railway.value.estimated_monthly_usd / reqs) * 1000;
});

const costPerVcHour = computed(() => {
    const hrs = total30dStats.value.vcHours;
    if (!railway.value.available || hrs <= 0.05) {
        return null;
    }
    return railway.value.estimated_monthly_usd / hrs;
});

function seriesByMeasurement(measurement: string) {
    return railway.value.metrics.find((m) => m.measurement === measurement)?.points ?? [];
}

const cpuPoints = computed(() => seriesByMeasurement("CPU_USAGE"));
const memPoints = computed(() => seriesByMeasurement("MEMORY_USAGE_GB"));

const cpuLabels = computed(() =>
    cpuPoints.value.map((p) => formatShortTime(p.ts, selectedRange.value)),
);
const cpuSeries = computed<ChartSeries[]>(() => [
    {
        id: "cpu",
        label: "vCPU 使用量",
        color: "#6366f1",
        values: cpuPoints.value.map((p) => p.value),
        fill: true,
    },
]);

const memLabels = computed(() =>
    memPoints.value.map((p) => formatShortTime(p.ts, selectedRange.value)),
);
const memSeries = computed<ChartSeries[]>(() => [
    {
        id: "mem",
        label: "メモリ (GB)",
        color: "#0ea5e9",
        values: memPoints.value.map((p) => p.value),
        fill: true,
    },
]);
</script>

<template>
    <AdminShell
        :owner="props.owner"
        active-path="/admin/cost"
        title="サーバーコスト & Railway インフラ"
        subtitle="Railway GraphQL API から今月の見込みコスト・リソース消費・ボリューム残量を参照します"
        :loading="loading"
        :last-updated="
            `${formatDateTime(railway.fetched_at)}${railway.cached ? ' (キャッシュ 2分)' : ''}`
        "
        @refresh="fetchCost(selectedRange, true)"
    >
        <template #controls>
            <div class="inline-flex rounded-lg border border-slate-200 bg-white p-0.5 dark:border-slate-800 dark:bg-slate-900">
                <button
                    type="button"
                    class="rounded-md px-3 py-1 text-xs font-medium"
                    :class="selectedRange === '24h' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-400'"
                    @click="fetchCost('24h', false)"
                >
                    24時間
                </button>
                <button
                    type="button"
                    class="rounded-md px-3 py-1 text-xs font-medium"
                    :class="selectedRange === '7d' ? 'bg-indigo-600 text-white' : 'text-slate-600 dark:text-slate-400'"
                    @click="fetchCost('7d', false)"
                >
                    7日間
                </button>
            </div>
        </template>

        <UAlert
            v-if="!railway.configured"
            class="mb-6"
            color="warning"
            variant="subtle"
            icon="i-lucide-settings"
            title="Railway API が未設定です"
            description="Cloudflare Workers のシークレット / 環境変数に RAILWAY_API_TOKEN（Account または Workspace トークン）および RAILWAY_PROJECT_ID / RAILWAY_ENVIRONMENT_ID / RAILWAY_SERVICE_ID / RAILWAY_VOLUME_ID を設定するとコストとメトリクスが表示されます。"
        />

        <UAlert
            v-else-if="railway.error"
            class="mb-6"
            color="warning"
            variant="subtle"
            icon="i-lucide-alert-triangle"
            title="Railway API の一部取得に警告があります"
            :description="railway.error"
        />

        <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <StatCard
                label="今月の見込みコスト (USD)"
                :value="railway.available ? formatUsd(railway.estimated_monthly_usd) : '-'"
                subtext="Railway estimatedUsage 集計"
                icon="i-lucide-wallet"
                badge-label="月額見込"
                badge-color="primary"
            />
            <StatCard
                label="当月ここまでの概算"
                :value="railway.available ? formatUsd(railway.current_cycle_usd) : '-'"
                subtext="当月 1 日 UTC からの消費量換算"
                icon="i-lucide-receipt"
            />
            <StatCard
                label="1,000 読み上げあたりコスト"
                :value="costPer1kRequests !== null ? formatUsd(costPer1kRequests) : '-'"
                :subtext="`過去30日 ${formatNumber(total30dStats.requests)} リクエスト基準`"
                icon="i-lucide-gauge"
            />
            <StatCard
                label="VC 1 時間あたりコスト"
                :value="costPerVcHour !== null ? formatUsd(costPerVcHour) : '-'"
                :subtext="`過去30日 ${total30dStats.vcHours.toFixed(1)} VC 時間基準`"
                icon="i-lucide-clock"
            />
        </div>

        <div class="mt-6 grid grid-cols-1 gap-4 lg:grid-cols-3">
            <UCard class="lg:col-span-2">
                <div class="mb-3">
                    <h2 class="text-sm font-semibold">リソース別コスト内訳</h2>
                    <p class="text-xs text-slate-500 dark:text-slate-400">
                        CPU / メモリ / ボリューム / ネットワーク送信別の当月消費と見込み金額
                    </p>
                </div>

                <div
                    v-if="railway.breakdown.length === 0"
                    class="py-8 text-center text-xs text-slate-500"
                >
                    内訳データがありません
                </div>
                <div v-else class="overflow-x-auto">
                    <table class="w-full text-left text-sm">
                        <thead class="border-b border-slate-200 text-xs text-slate-500 dark:border-slate-800 dark:text-slate-400">
                            <tr>
                                <th class="pb-2.5 pr-4 font-medium">項目</th>
                                <th class="pb-2.5 pr-4 font-medium">当月消費量</th>
                                <th class="pb-2.5 font-medium text-right">今月見込み (USD)</th>
                            </tr>
                        </thead>
                        <tbody class="divide-y divide-slate-100 dark:divide-slate-800/70">
                            <tr v-for="row in railway.breakdown" :key="row.measurement">
                                <td class="py-3 pr-4 font-medium">{{ row.label }}</td>
                                <td class="py-3 pr-4 tabular-nums text-slate-600 dark:text-slate-300">
                                    {{
                                        row.current_value < 100 && !Number.isInteger(row.current_value)
                                            ? row.current_value.toFixed(2)
                                            : formatNumber(row.current_value)
                                    }} {{ row.unit }}
                                </td>
                                <td class="py-3 text-right font-semibold tabular-nums">
                                    {{ formatUsd(row.estimated_usd) }}
                                </td>
                            </tr>
                        </tbody>
                    </table>
                </div>
            </UCard>

            <div class="space-y-4">
                <UCard>
                    <div class="mb-3 flex items-center justify-between">
                        <h3 class="text-sm font-semibold">ボリューム (/data)</h3>
                        <UBadge
                            v-if="railway.volume"
                            :color="railway.volume.usage_ratio > 0.85 ? 'warning' : 'success'"
                            variant="subtle"
                            size="xs"
                        >
                            {{ formatPercent(railway.volume.usage_ratio) }}
                        </UBadge>
                    </div>
                    <template v-if="railway.volume">
                        <p class="text-xl font-bold tabular-nums">
                            {{ railway.volume.current_size_mb }} / {{ railway.volume.size_mb }} MB
                        </p>
                        <div class="mt-3 h-2.5 w-full overflow-hidden rounded-full bg-slate-200 dark:bg-slate-800">
                            <div
                                class="h-full rounded-full"
                                :class="railway.volume.usage_ratio > 0.85 ? 'bg-amber-500' : 'bg-indigo-500'"
                                :style="{ width: `${Math.min(100, railway.volume.usage_ratio * 100).toFixed(1)}%` }"
                            />
                        </div>
                        <p class="mt-2 font-mono text-xs text-slate-500">{{ railway.volume.id }}</p>
                    </template>
                    <p v-else class="text-xs text-slate-500">
                        RAILWAY_VOLUME_ID 未設定またはデータなし
                    </p>
                </UCard>

                <UCard>
                    <h3 class="mb-3 text-sm font-semibold">最新デプロイ & インフラ</h3>
                    <div v-if="railway.latest_deployment" class="space-y-2 text-xs">
                        <div class="flex justify-between">
                            <span class="text-slate-500">ステータス</span>
                            <UBadge
                                :color="railway.latest_deployment.status === 'SUCCESS' ? 'success' : 'warning'"
                                variant="subtle"
                                size="xs"
                            >
                                {{ railway.latest_deployment.status }}
                            </UBadge>
                        </div>
                        <div class="flex justify-between">
                            <span class="text-slate-500">デプロイ時刻</span>
                            <span class="tabular-nums">{{ formatDateTime(railway.latest_deployment.created_at) }}</span>
                        </div>
                        <div class="flex justify-between">
                            <span class="text-slate-500">リージョン</span>
                            <span class="font-mono">{{ railway.latest_deployment.region ?? "asia-southeast1-eqsg3a" }}</span>
                        </div>
                        <div class="flex justify-between">
                            <span class="text-slate-500">フロントエンド</span>
                            <span>Cloudflare Workers (無料/従量枠)</span>
                        </div>
                    </div>
                    <p v-else class="text-xs text-slate-500">
                        デプロイ情報なし（Bot ヘルス: {{ overview.online ? "応答あり" : "未応答" }}）
                    </p>
                </UCard>
            </div>
        </div>

        <div class="mt-6 grid grid-cols-1 gap-4 lg:grid-cols-2">
            <LineChart
                :title="`Railway vCPU 使用推移 (${selectedRange})`"
                subtitle="Railway metrics (CPU_USAGE)"
                :labels="cpuLabels"
                :series="cpuSeries"
                unit="vCPU"
            />
            <LineChart
                :title="`Railway メモリ使用推移 (${selectedRange})`"
                subtitle="Railway metrics (MEMORY_USAGE_GB)"
                :labels="memLabels"
                :series="memSeries"
                unit="GB"
            />
        </div>
    </AdminShell>
</template>
