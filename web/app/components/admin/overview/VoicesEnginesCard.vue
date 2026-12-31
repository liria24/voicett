<script setup lang="ts">
import type { AdminOverviewResponse } from "~~/shared/types/voicett";
import { formatNumber, formatProviderName } from "~~/shared/utils/format";

const props = withDefaults(
    defineProps<{
        overview: AdminOverviewResponse | null;
        pending?: boolean;
        flat?: boolean;
    }>(),
    {
        pending: false,
        flat: false,
    },
);

interface EngineShareSegment {
    id: string;
    label: string;
    shortLabel: string;
    value: number;
    pct: number;
    colorClass: string;
}

const engineDistribution = computed<{
    total: number;
    summaryText: string;
    segments: EngineShareSegment[];
}>(() => {
    const store = props.overview?.store;
    if (!store) {
        return { total: 0, summaryText: "", segments: [] };
    }
    const prefCounts = store.user_pref_providers ?? {};
    const prefTotal =
        (prefCounts.voicevox ?? 0) + (prefCounts.chibi ?? 0) + (prefCounts.openjtalk ?? 0);
    const counts = prefTotal > 0 ? prefCounts : (store.guild_default_providers ?? {});

    const raw = [
        {
            id: "voicevox",
            label: "VOICEVOX",
            shortLabel: "VV",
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
    const total = raw.reduce((acc, item) => acc + item.value, 0);
    const segments: EngineShareSegment[] = raw.map((item) => ({
        ...item,
        pct: total > 0 ? (item.value / total) * 100 : 0,
    }));
    const summaryText =
        total > 0
            ? segments
                  .map((seg) => {
                      const pctLabel =
                          seg.value > 0 && seg.pct < 0.5 ? "<1%" : `${Math.round(seg.pct)}%`;
                      return `${seg.shortLabel} ${pctLabel}`;
                  })
                  .join(" · ")
            : "";
    return { total, summaryText, segments };
});

const topVoices = computed(() => (props.overview?.store.popular_voices ?? []).slice(0, 8));
</script>

<template>
    <AdminCard title="Voices & engines" meta="All time" :flat="props.flat" class="h-full">
        <div v-if="pending && !overview" class="space-y-3" aria-hidden="true">
            <USkeleton class="h-2 w-full rounded-full" />
            <USkeleton v-for="n in 5" :key="n" class="h-7 w-full rounded" />
        </div>

        <template v-else-if="overview">
            <div
                v-if="engineDistribution.total > 0"
                class="mb-4 border-b border-neutral-100 pb-4 dark:border-neutral-900"
            >
                <div class="mb-2 flex items-baseline justify-between gap-2 text-[12px]/4">
                    <span class="text-neutral-500 dark:text-neutral-400">Engine share</span>
                    <span class="font-mono tabular-nums text-neutral-600 dark:text-neutral-300">
                        {{ engineDistribution.summaryText }}
                    </span>
                </div>
                <div
                    class="flex h-2 w-full gap-0.5 overflow-hidden rounded-full bg-neutral-100 dark:bg-neutral-900"
                >
                    <template v-for="(seg, idx) in engineDistribution.segments" :key="seg.id">
                        <UTooltip
                            v-if="seg.value > 0"
                            :text="`${seg.label}: ${formatNumber(seg.value)} (${seg.pct < 0.5 ? '<1%' : `${Math.round(seg.pct)}%`})`"
                        >
                            <div
                                class="voicett-anim-seg h-full"
                                :class="seg.colorClass"
                                :style="{
                                    width: `${seg.pct.toFixed(2)}%`,
                                    '--d': `${idx * 45}ms`,
                                }"
                            />
                        </UTooltip>
                    </template>
                </div>
            </div>

            <AdminEmptyState
                v-if="topVoices.length === 0"
                description="No voice preferences yet."
                padding-class="py-6"
            />

            <ol v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <li
                    v-for="(voice, idx) in topVoices"
                    :key="`${voice.provider}-${voice.style_id ?? voice.voice_id}-${idx}`"
                    class="flex items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                >
                    <div class="flex min-w-0 items-baseline gap-2.5">
                        <span
                            class="w-5 shrink-0 font-mono text-[12px]/5 tabular-nums text-neutral-400 dark:text-neutral-500"
                        >
                            {{ String(idx + 1).padStart(2, "0") }}
                        </span>
                        <span
                            class="truncate text-[13.5px]/5 font-medium text-neutral-950 dark:text-white"
                            :title="voice.label"
                        >
                            {{ voice.label }}
                        </span>
                        <span
                            class="shrink-0 font-mono text-[11.5px]/4 text-neutral-500 dark:text-neutral-400"
                        >
                            {{ formatProviderName(voice.provider) }}
                        </span>
                    </div>

                    <UTooltip :text="`${voice.manual_count} manual · ${voice.auto_count} auto`">
                        <span
                            class="shrink-0 font-mono text-[12.5px]/5 tabular-nums text-neutral-950 dark:text-white"
                        >
                            {{ formatNumber(voice.user_count) }}
                        </span>
                    </UTooltip>
                </li>
            </ol>
        </template>

        <AdminEmptyState v-else description="No voice data available." padding-class="py-6" />
    </AdminCard>
</template>
