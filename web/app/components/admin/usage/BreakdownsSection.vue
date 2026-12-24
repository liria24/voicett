<script setup lang="ts">
import { computed } from "vue";
import type { DistributionSegment } from "~/components/BarDistribution.vue";
import type { AdminOverviewResponse } from "~~/shared/types/voicett";
import { formatNumber, formatPercent, formatProviderName } from "~~/shared/utils/format";

const props = defineProps<{
    overview: AdminOverviewResponse | null;
    pending: boolean;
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
    <div v-if="overview" class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-3">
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
                    {{ formatNumber(overview.store.configured_guilds) }} guilds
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
        v-else-if="pending"
        class="mt-6 grid grid-cols-1 gap-6 lg:grid-cols-3"
        aria-hidden="true"
    >
        <USkeleton class="h-44 rounded-xl" />
        <USkeleton class="h-44 rounded-xl" />
        <USkeleton class="h-44 rounded-xl" />
    </div>

    <section
        v-if="overview"
        class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <h2 class="mb-4 text-[14px] font-semibold text-neutral-950 dark:text-white">Top voices</h2>

        <AdminEmptyState
            v-if="overview.store.popular_voices.length === 0"
            description="No voice preferences yet."
            padding-class="py-6"
        />

        <ol v-else class="grid grid-cols-1 gap-x-10 md:grid-cols-2">
            <li
                v-for="(v, idx) in overview.store.popular_voices"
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
</template>
