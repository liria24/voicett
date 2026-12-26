<script setup lang="ts">
import type { AdminOverviewResponse, TimeRange } from "~~/shared/types/voicett";
import {
    formatBytes,
    formatNumber,
    formatPercent,
    formatProviderName,
} from "~~/shared/utils/format";

export interface UsageCacheSummary {
    requests: number;
    cacheHits: number;
    synthesized: number;
    errors: number;
    hitRate: number;
}

interface ProviderSegmentRow {
    id: string;
    label: string;
    shortLabel: string;
    value: number;
    pct: number;
    colorClass: string;
}

const props = defineProps<{
    overview: AdminOverviewResponse | null;
    range: TimeRange;
    cacheSummary: UsageCacheSummary | null;
    pending: boolean;
    cachePending?: boolean;
}>();

function formatSharePct(value: number, pct: number): string {
    if (value > 0 && pct < 0.5) {
        return "<1%";
    }
    return `${pct.toFixed(0)}%`;
}

function buildProviderDistribution(map: Record<string, number> | undefined): {
    total: number;
    segments: ProviderSegmentRow[];
} {
    const counts = map ?? {};
    const raw = [
        {
            id: "voicevox",
            label: "VOICEVOX",
            shortLabel: "VOICEVOX",
            value: Math.max(0, counts.voicevox ?? 0),
            colorClass: "bg-neutral-950 dark:bg-white",
        },
        {
            id: "chibi",
            label: "Chibi-TTS",
            shortLabel: "Chibi",
            value: Math.max(0, counts.chibi ?? 0),
            colorClass: "bg-neutral-500 dark:bg-neutral-400",
        },
        {
            id: "openjtalk",
            label: "Open JTalk",
            shortLabel: "OJT",
            value: Math.max(0, counts.openjtalk ?? 0),
            colorClass: "bg-neutral-300 dark:bg-neutral-700",
        },
    ];
    const total = raw.reduce((sum, item) => sum + item.value, 0);
    return {
        total,
        segments: raw.map((item) => ({
            ...item,
            pct: total > 0 ? (item.value / total) * 100 : 0,
        })),
    };
}

const guildDefaultDist = computed(() =>
    buildProviderDistribution(props.overview?.store.guild_default_providers),
);

const userPrefDist = computed(() =>
    buildProviderDistribution(props.overview?.store.user_pref_providers),
);

const cacheRows = computed(() => {
    const c = props.cacheSummary;
    if (!c || c.requests <= 0) {
        return [];
    }
    const rows = [
        {
            id: "hits",
            label: "Cache hit",
            value: c.cacheHits,
            pct: (c.cacheHits / c.requests) * 100,
            colorClass: "bg-emerald-500",
        },
        {
            id: "synth",
            label: "Synthesized",
            value: c.synthesized,
            pct: (c.synthesized / c.requests) * 100,
            colorClass: "bg-neutral-400 dark:bg-neutral-600",
        },
    ];
    if (c.errors > 0) {
        rows.push({
            id: "errors",
            label: "Errors",
            value: c.errors,
            pct: (c.errors / c.requests) * 100,
            colorClass: "bg-rose-500",
        });
    }
    return rows;
});

const audioCacheStorage = computed(() => {
    const ov = props.overview;
    if (!ov) {
        return null;
    }
    const cache = ov.store.audio_cache;
    const maxBytes = ov.audio_cache_max_bytes;
    const fillRatio = maxBytes > 0 ? Math.min(1, cache.total_bytes / maxBytes) : 0;
    const metaParts: string[] = [];
    if (cache.max_entries > 0) {
        metaParts.push(
            `${formatNumber(cache.total_entries)} / ${formatNumber(cache.max_entries)} entries`,
        );
    } else if (cache.total_entries > 0) {
        metaParts.push(`${formatNumber(cache.total_entries)} entries`);
    }
    if (props.range !== "24h") {
        metaParts.push(`24h ${formatPercent(ov.telemetry.last_24h.cache_hit_rate)}`);
    } else {
        metaParts.push(`7d ${formatPercent(ov.telemetry.last_7d.cache_hit_rate)}`);
    }
    return {
        usedLabel: formatBytes(cache.total_bytes),
        maxLabel: maxBytes > 0 ? formatBytes(maxBytes) : null,
        hasLimit: maxBytes > 0,
        fillPct: Math.min(100, Math.max(0, Math.round(fillRatio * 1000) / 10)),
        metaText: metaParts.join(" · "),
    };
});

const adoptionRates = computed(() => {
    const st = props.overview?.store;
    if (!st || st.configured_guilds <= 0) {
        return [];
    }
    const base = st.configured_guilds;
    const dictBase = Math.max(base, props.overview?.total_guilds ?? 0, st.dict_guilds);
    const dictDetail =
        st.total_dict_entries > 0
            ? `${st.dict_guilds} · ${formatNumber(st.total_dict_entries)} terms`
            : String(st.dict_guilds);
    return [
        {
            label: "Auto-read VC chat",
            detail: String(st.auto_read_tiv_guilds),
            ratio: Math.min(1, Math.max(0, st.auto_read_tiv_guilds / base)),
        },
        {
            label: "Member dict edits",
            detail: String(st.allow_member_dict_guilds),
            ratio: Math.min(1, Math.max(0, st.allow_member_dict_guilds / base)),
        },
        {
            label: "Custom dictionary",
            detail: dictDetail,
            ratio: dictBase > 0 ? Math.min(1, Math.max(0, st.dict_guilds / dictBase)) : 0,
        },
        {
            label: "Auto-assign voice",
            detail: String(st.auto_assign_guilds),
            ratio: Math.min(1, Math.max(0, st.auto_assign_guilds / base)),
        },
        {
            label: "VC members only",
            detail: String(st.read_vc_members_only_guilds),
            ratio: Math.min(1, Math.max(0, st.read_vc_members_only_guilds / base)),
        },
    ];
});
</script>

<template>
    <div v-if="overview || cacheSummary" class="mt-6 grid grid-cols-1 gap-6 xl:grid-cols-3">
        <!-- 1. Cache & audio store -->
        <section
            class="flex flex-col rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-3.5 flex items-baseline justify-between gap-2">
                <h2
                    class="whitespace-nowrap text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                >
                    Cache &amp; audio store
                </h2>
                <span class="text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400">
                    {{ range }}
                </span>
            </div>

            <div v-if="cachePending" class="flex-1 space-y-3" aria-hidden="true">
                <USkeleton class="h-7 w-24 rounded" />
                <USkeleton class="h-1.5 w-full rounded-full" />
                <USkeleton class="h-4 w-full rounded" />
                <USkeleton class="h-4 w-full rounded" />
            </div>

            <div
                v-else-if="!cacheSummary || cacheSummary.requests <= 0"
                class="flex flex-1 items-center justify-center py-4"
            >
                <AdminEmptyState description="No requests for this range." padding-class="p-0" />
            </div>

            <template v-else>
                <div class="flex flex-wrap items-baseline justify-between gap-2">
                    <p
                        class="text-trim text-[22px] font-semibold leading-none tracking-tight tabular-nums text-neutral-950 dark:text-white"
                    >
                        {{ formatPercent(cacheSummary.hitRate) }}
                    </p>
                    <p class="text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400">
                        {{ formatNumber(cacheSummary.requests) }} reqs<template
                            v-if="cacheSummary.errors > 0"
                        >
                            ·
                            <span class="text-rose-700 dark:text-rose-400">
                                {{ formatNumber(cacheSummary.errors) }} err
                            </span>
                        </template>
                    </p>
                </div>

                <div
                    class="mt-3.5 flex h-1.5 w-full overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
                >
                    <UTooltip
                        v-for="row in cacheRows"
                        :key="row.id"
                        :text="`${row.label}: ${formatNumber(row.value)} (${row.pct.toFixed(1)}%)`"
                    >
                        <div
                            class="h-full"
                            :class="row.colorClass"
                            :style="{ width: `${row.pct.toFixed(2)}%` }"
                        />
                    </UTooltip>
                </div>

                <div class="mt-3.5 divide-y divide-neutral-100 dark:divide-neutral-900">
                    <div
                        v-for="row in cacheRows"
                        :key="`row-${row.id}`"
                        class="flex items-center justify-between gap-3 py-1.5 text-[13px]/5 whitespace-nowrap first:pt-0 last:pb-0"
                    >
                        <div class="flex min-w-0 items-center gap-2">
                            <span
                                class="size-2 shrink-0 rounded-full"
                                :class="row.colorClass"
                                aria-hidden="true"
                            />
                            <span class="truncate text-neutral-700 dark:text-neutral-300">
                                {{ row.label }}
                            </span>
                        </div>
                        <div class="flex shrink-0 items-center gap-2.5 tabular-nums">
                            <span class="font-medium text-neutral-950 dark:text-white">
                                {{ formatNumber(row.value) }}
                            </span>
                            <span class="w-9 text-right text-neutral-500 dark:text-neutral-400">
                                {{ formatSharePct(row.value, row.pct) }}
                            </span>
                        </div>
                    </div>
                </div>
            </template>

            <div v-if="audioCacheStorage" class="mt-auto pt-4">
                <div class="border-t border-neutral-100 pt-3.5 dark:border-neutral-900">
                    <div
                        class="mb-1.5 flex flex-wrap items-baseline justify-between gap-x-2 gap-y-0.5 text-[12px]/4 tabular-nums"
                    >
                        <span class="text-neutral-500 dark:text-neutral-400">
                            Audio cache storage
                        </span>
                        <span class="whitespace-nowrap">
                            <span class="font-medium text-neutral-950 dark:text-white">
                                {{ audioCacheStorage.usedLabel }}
                            </span>
                            <span
                                v-if="audioCacheStorage.maxLabel"
                                class="text-neutral-500 dark:text-neutral-400"
                            >
                                / {{ audioCacheStorage.maxLabel }}
                            </span>
                        </span>
                    </div>
                    <UProgress
                        v-if="audioCacheStorage.hasLimit"
                        :model-value="audioCacheStorage.fillPct"
                        :max="100"
                        color="neutral"
                        size="sm"
                        :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                    />
                    <p
                        v-if="audioCacheStorage.metaText"
                        class="mt-2 text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ audioCacheStorage.metaText }}
                    </p>
                </div>
            </div>
        </section>

        <!-- 2. Engine distribution (Guild defaults + User preferences unified) -->
        <section
            v-if="overview"
            class="flex flex-col rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-3.5 flex items-baseline justify-between gap-2">
                <h2
                    class="whitespace-nowrap text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                >
                    Engine distribution
                </h2>
                <span class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">All time</span>
            </div>

            <!-- Guild defaults -->
            <div>
                <div class="mb-2 flex items-baseline justify-between gap-2 text-[12px]/4">
                    <span class="font-medium text-neutral-700 dark:text-neutral-300">
                        Guild defaults
                    </span>
                    <span class="tabular-nums text-neutral-500 dark:text-neutral-400">
                        {{ formatNumber(overview.store.configured_guilds) }} guilds
                    </span>
                </div>

                <p
                    v-if="guildDefaultDist.total <= 0"
                    class="py-2 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    No configured guilds.
                </p>

                <template v-else>
                    <div
                        class="flex h-1.5 w-full overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
                    >
                        <template v-for="seg in guildDefaultDist.segments" :key="`gd-${seg.id}`">
                            <UTooltip
                                v-if="seg.value > 0"
                                :text="`${seg.label}: ${formatNumber(seg.value)} (${formatSharePct(seg.value, seg.pct)})`"
                            >
                                <div
                                    class="h-full"
                                    :class="seg.colorClass"
                                    :style="{ width: `${seg.pct.toFixed(2)}%` }"
                                />
                            </UTooltip>
                        </template>
                    </div>
                    <div
                        class="mt-2.5 flex flex-wrap items-center gap-x-3.5 gap-y-1 text-[12px]/4 tabular-nums"
                    >
                        <span
                            v-for="seg in guildDefaultDist.segments"
                            :key="`gd-lbl-${seg.id}`"
                            class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                        >
                            <span
                                class="size-1.5 shrink-0 rounded-full"
                                :class="seg.colorClass"
                                aria-hidden="true"
                            />
                            <span>{{ seg.shortLabel }}</span>
                            <span class="font-medium text-neutral-950 dark:text-white">
                                {{ formatSharePct(seg.value, seg.pct) }}
                            </span>
                            <span>({{ formatNumber(seg.value) }})</span>
                        </span>
                    </div>
                </template>
            </div>

            <!-- User preferences -->
            <div class="mt-4 border-t border-neutral-100 pt-4 dark:border-neutral-900">
                <div class="mb-2 flex items-baseline justify-between gap-2 text-[12px]/4">
                    <span class="font-medium text-neutral-700 dark:text-neutral-300">
                        User preferences
                    </span>
                    <span class="tabular-nums text-neutral-500 dark:text-neutral-400">
                        {{ formatNumber(overview.store.total_user_prefs) }} prefs
                    </span>
                </div>

                <p
                    v-if="userPrefDist.total <= 0"
                    class="py-2 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    No user preferences yet.
                </p>

                <template v-else>
                    <div
                        class="flex h-1.5 w-full overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
                    >
                        <template v-for="seg in userPrefDist.segments" :key="`up-${seg.id}`">
                            <UTooltip
                                v-if="seg.value > 0"
                                :text="`${seg.label}: ${formatNumber(seg.value)} (${formatSharePct(seg.value, seg.pct)})`"
                            >
                                <div
                                    class="h-full"
                                    :class="seg.colorClass"
                                    :style="{ width: `${seg.pct.toFixed(2)}%` }"
                                />
                            </UTooltip>
                        </template>
                    </div>
                    <div
                        class="mt-2.5 flex flex-wrap items-center gap-x-3.5 gap-y-1 text-[12px]/4 tabular-nums"
                    >
                        <span
                            v-for="seg in userPrefDist.segments"
                            :key="`up-lbl-${seg.id}`"
                            class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                        >
                            <span
                                class="size-1.5 shrink-0 rounded-full"
                                :class="seg.colorClass"
                                aria-hidden="true"
                            />
                            <span>{{ seg.shortLabel }}</span>
                            <span class="font-medium text-neutral-950 dark:text-white">
                                {{ formatSharePct(seg.value, seg.pct) }}
                            </span>
                            <span>({{ formatNumber(seg.value) }})</span>
                        </span>
                    </div>
                    <p
                        class="mt-3 text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ formatNumber(overview.store.manual_user_prefs) }} manual ·
                        {{ formatNumber(overview.store.auto_user_prefs) }} auto-assigned
                    </p>
                </template>
            </div>
        </section>
        <USkeleton v-else-if="pending" class="h-60 rounded-xl" aria-hidden="true" />

        <!-- 3. Feature adoption (includes Custom dictionary) -->
        <section
            v-if="overview"
            class="flex flex-col rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-3.5 flex items-baseline justify-between gap-2">
                <h2
                    class="whitespace-nowrap text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                >
                    Feature adoption
                </h2>
                <span class="text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400">
                    {{ formatNumber(overview.store.configured_guilds) }} guilds
                </span>
            </div>

            <div
                v-if="adoptionRates.length === 0"
                class="flex flex-1 items-center justify-center py-6"
            >
                <AdminEmptyState description="No data." padding-class="p-0" />
            </div>

            <div v-else class="space-y-3">
                <div v-for="item in adoptionRates" :key="item.label">
                    <div class="mb-1.5 flex items-baseline justify-between gap-2 text-[13px]/5">
                        <span class="truncate text-neutral-700 dark:text-neutral-300">
                            {{ item.label }}
                        </span>
                        <span class="shrink-0 whitespace-nowrap tabular-nums">
                            <span class="font-medium text-neutral-950 dark:text-white">
                                {{ formatPercent(item.ratio, 0) }}
                            </span>
                            <span
                                class="ml-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                {{ item.detail }}
                            </span>
                        </span>
                    </div>
                    <UProgress
                        :model-value="
                            Math.min(100, Math.max(0, Math.round(item.ratio * 1000) / 10))
                        "
                        :max="100"
                        color="neutral"
                        size="sm"
                        :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                    />
                </div>
            </div>
        </section>
        <USkeleton v-else-if="pending" class="h-60 rounded-xl" aria-hidden="true" />
    </div>

    <div v-else-if="pending" class="mt-6 grid grid-cols-1 gap-6 xl:grid-cols-3" aria-hidden="true">
        <USkeleton class="h-60 rounded-xl" />
        <USkeleton class="h-60 rounded-xl" />
        <USkeleton class="h-60 rounded-xl" />
    </div>

    <AdminCard v-if="overview" title="Top voices" meta="All time" class="mt-6">
        <AdminEmptyState
            v-if="overview.store.popular_voices.length === 0"
            description="No voice preferences yet."
            padding-class="py-6"
        />

        <ol v-else class="grid grid-cols-1 gap-x-10 md:grid-cols-2">
            <li
                v-for="(v, idx) in overview.store.popular_voices"
                :key="`${v.provider}-${v.style_id ?? v.voice_id}-${idx}`"
                class="flex items-center justify-between gap-4 border-b border-neutral-100 py-2.5 first:pt-0 last:border-b-0 last:pb-0 md:nth-[-n+2]:pt-0 md:nth-last-[-n+2]:border-b-0 md:nth-last-[-n+2]:pb-0 dark:border-neutral-900"
            >
                <div class="flex min-w-0 items-baseline gap-2.5">
                    <span
                        class="w-4 shrink-0 text-[13px]/5 text-neutral-500 tabular-nums dark:text-neutral-400"
                    >
                        {{ idx + 1 }}
                    </span>
                    <span
                        class="truncate text-[14px]/5 font-medium text-neutral-950 dark:text-white"
                        :title="v.label"
                    >
                        {{ v.label }}
                    </span>
                    <span
                        class="shrink-0 whitespace-nowrap text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                    >
                        {{ formatProviderName(v.provider) }}
                    </span>
                </div>

                <UTooltip :text="`${v.manual_count} manual, ${v.auto_count} auto`">
                    <span class="shrink-0 whitespace-nowrap text-[13px]/5 tabular-nums">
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
    </AdminCard>
</template>
