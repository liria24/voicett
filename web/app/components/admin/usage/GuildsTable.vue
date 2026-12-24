<script setup lang="ts">
import { computed, ref } from "vue";
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import type { AdminGuildItem } from "~~/shared/types/voicett";
import {
    formatAudioMs,
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatProviderName,
} from "~~/shared/utils/format";

type GuildSort = "requests" | "vc_time" | "dict";

const props = defineProps<{
    guilds: AdminGuildItem[];
    pending: boolean;
}>();

const searchQuery = ref("");
const sortBy = ref<GuildSort>("requests");

const sortOptions: readonly SegmentedOption<GuildSort>[] = [
    { value: "requests", label: "Requests" },
    { value: "vc_time", label: "VC time" },
    { value: "dict", label: "Dict" },
];

const sortedGuilds = computed(() => {
    const list = [...props.guilds];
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
</script>

<template>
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

                <SegmentedControl v-model="sortBy" :options="sortOptions" label="Sort guilds" />
            </div>
        </div>

        <USkeleton v-if="pending" class="h-32 w-full rounded-lg" aria-hidden="true" />

        <AdminEmptyState
            v-else-if="filteredGuilds.length === 0"
            description="No matching guilds."
            padding-class="py-8"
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
                    <tr v-for="g in filteredGuilds" :key="g.guild_id">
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
</template>
