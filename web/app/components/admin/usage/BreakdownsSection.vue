<script setup lang="ts">
import type { AdminOverviewResponse, TimeRange } from "~~/shared/types/voicett";
import {
    formatBytes,
    formatNumber,
    formatPercent,
    formatProviderName,
} from "~~/shared/utils/format";

import type { DistributionSegment } from "~/components/BarDistribution.vue";

export interface UsageCacheSummary {
    requests: number;
    cacheHits: number;
    synthesized: number;
    errors: number;
    hitRate: number;
}

const props = defineProps<{
    overview: AdminOverviewResponse | null;
    range: TimeRange;
    cacheSummary: UsageCacheSummary | null;
    pending: boolean;
    cachePending?: boolean;
}>();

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

const guildDefaultProviderSegments = computed<DistributionSegment[]>(() =>
    buildProviderSegments(props.overview?.store.guild_default_providers),
);

const userPrefProviderSegments = computed<DistributionSegment[]>(() =>
    buildProviderSegments(props.overview?.store.user_pref_providers),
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

const cacheFootnote = computed(() => {
    const ov = props.overview;
    if (!ov) {
        return undefined;
    }
    const parts: string[] = [];
    if (props.range !== "24h") {
        parts.push(`24h: ${formatPercent(ov.telemetry.last_24h.cache_hit_rate)}`);
    }
    if (props.range !== "7d") {
        parts.push(`7d: ${formatPercent(ov.telemetry.last_7d.cache_hit_rate)}`);
    }
    const cache = ov.store.audio_cache;
    parts.push(
        `Audio cache ${formatBytes(cache.total_bytes)} / ${formatBytes(ov.audio_cache_max_bytes)}`,
    );
    return parts.join(" · ");
});

const adoptionRates = computed(() => {
    const st = props.overview?.store;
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
</script>

<template>
    <div v-if="overview || cacheSummary" class="mt-6 grid grid-cols-1 gap-6 md:grid-cols-2">
        <!-- Cache Hit (range-synced, elevated from removed top StatGrid) -->
        <section
            class="flex flex-col rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2
                    class="whitespace-nowrap text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                >
                    Cache hit
                </h2>
                <span class="text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400">
                    {{ range }}
                </span>
            </div>

            <div v-if="cachePending" class="flex-1 space-y-3" aria-hidden="true">
                <USkeleton class="h-7 w-24 rounded" />
                <USkeleton class="h-2 w-full rounded-full" />
                <USkeleton class="h-4 w-full rounded" />
                <USkeleton class="h-4 w-full rounded" />
            </div>

            <div
                v-else-if="!cacheSummary || cacheSummary.requests <= 0"
                class="flex flex-1 items-center justify-center py-6"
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
                            <span class="text-rose-600 dark:text-rose-400">
                                {{ formatNumber(cacheSummary.errors) }} err
                            </span>
                        </template>
                    </p>
                </div>

                <div
                    class="mt-4 flex h-2 w-full overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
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

                <div class="mt-4 divide-y divide-neutral-100 dark:divide-neutral-900">
                    <div
                        v-for="row in cacheRows"
                        :key="`row-${row.id}`"
                        class="flex items-center justify-between gap-3 py-2 text-[13px]/5 whitespace-nowrap first:pt-0 last:pb-0"
                    >
                        <div class="flex min-w-0 items-center gap-2">
                            <span class="size-2 shrink-0 rounded-full" :class="row.colorClass" />
                            <span class="truncate text-neutral-700 dark:text-neutral-300">
                                {{ row.label }}
                            </span>
                        </div>
                        <div class="flex shrink-0 items-center gap-2.5 tabular-nums">
                            <span class="font-medium text-neutral-950 dark:text-white">
                                {{ formatNumber(row.value) }}
                            </span>
                            <span class="w-10 text-right text-neutral-500 dark:text-neutral-400">
                                {{ row.pct.toFixed(0) }}%
                            </span>
                        </div>
                    </div>
                </div>

                <div v-if="cacheFootnote" class="mt-auto pt-4">
                    <p
                        class="border-t border-neutral-100 pt-3 text-[13px]/5 tabular-nums text-neutral-500 dark:border-neutral-900 dark:text-neutral-400"
                    >
                        {{ cacheFootnote }}
                    </p>
                </div>
            </template>
        </section>

        <!-- Feature adoption -->
        <section
            v-if="overview"
            class="flex flex-col rounded-xl border border-neutral-200 bg-white p-4 sm:p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2
                    class="whitespace-nowrap text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                >
                    Feature adoption
                </h2>
                <span class="text-[13px]/5 text-neutral-500 tabular-nums dark:text-neutral-400">
                    {{ formatNumber(overview.store.configured_guilds) }} guilds · All time
                </span>
            </div>

            <div
                v-if="adoptionRates.length === 0"
                class="flex flex-1 items-center justify-center py-6"
            >
                <AdminEmptyState description="No data." padding-class="p-0" />
            </div>

            <div v-else class="space-y-3.5">
                <div v-for="item in adoptionRates" :key="item.label">
                    <div class="mb-1.5 flex items-baseline justify-between gap-2 text-[13px]/5">
                        <span class="text-neutral-700 dark:text-neutral-300">
                            {{ item.label }}
                        </span>
                        <span class="whitespace-nowrap tabular-nums">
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
        <USkeleton v-else class="h-48 rounded-xl" aria-hidden="true" />

        <BarDistribution
            v-if="overview"
            title="Guild defaults"
            :summary="`${formatNumber(overview.store.configured_guilds)} guilds · All time`"
            :segments="guildDefaultProviderSegments"
        />
        <USkeleton v-else class="h-44 rounded-xl" aria-hidden="true" />

        <BarDistribution
            v-if="overview"
            title="User preferences"
            :summary="`${formatNumber(overview.store.total_user_prefs)} prefs · All time`"
            :footnote="`${formatNumber(overview.store.manual_user_prefs)} manual · ${formatNumber(overview.store.auto_user_prefs)} auto`"
            :segments="userPrefProviderSegments"
        />
        <USkeleton v-else class="h-44 rounded-xl" aria-hidden="true" />
    </div>

    <div v-else-if="pending" class="mt-6 grid grid-cols-1 gap-6 md:grid-cols-2" aria-hidden="true">
        <USkeleton class="h-48 rounded-xl" />
        <USkeleton class="h-48 rounded-xl" />
        <USkeleton class="h-44 rounded-xl" />
        <USkeleton class="h-44 rounded-xl" />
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
