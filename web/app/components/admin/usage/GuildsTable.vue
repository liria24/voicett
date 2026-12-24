<script setup lang="ts">
import type { AdminGuildItem, TimeRange } from "~~/shared/types/voicett";
import {
    formatAudioMs,
    formatDurationSeconds,
    formatNumber,
    formatPercent,
    formatProviderName,
} from "~~/shared/utils/format";

type GuildSortKey = "requests" | "cache" | "audio" | "vc_time" | "dict" | "last_active";
type SortDirection = "desc" | "asc";

const props = defineProps<{
    guilds: AdminGuildItem[];
    range: TimeRange;
    totalDictEntries?: number;
    pending: boolean;
}>();

const searchQuery = ref("");
const sortBy = ref<GuildSortKey>("requests");
const sortDir = ref<SortDirection>("desc");
const copiedGuildId = ref<string | null>(null);
let copyResetTimer: ReturnType<typeof setTimeout> | null = null;

function toggleSort(key: GuildSortKey): void {
    if (sortBy.value === key) {
        sortDir.value = sortDir.value === "desc" ? "asc" : "desc";
    } else {
        sortBy.value = key;
        sortDir.value = "desc";
    }
}

function ariaSortFor(key: GuildSortKey): "ascending" | "descending" | "none" {
    if (sortBy.value !== key) {
        return "none";
    }
    return sortDir.value === "asc" ? "ascending" : "descending";
}

function isSortMetricMissing(g: AdminGuildItem, key: GuildSortKey): boolean {
    if (key === "cache") {
        return g.requests <= 0;
    }
    if (key === "last_active") {
        return !g.last_active_day;
    }
    return false;
}

function sortMetricValue(g: AdminGuildItem, key: GuildSortKey): number | string {
    switch (key) {
        case "cache":
            return g.cache_hit_rate;
        case "audio":
            return g.audio_ms_sum;
        case "vc_time":
            return g.active_vc_seconds;
        case "dict":
            return g.dict_count;
        case "last_active":
            return g.last_active_day ?? "";
        default:
            return g.requests;
    }
}

const sortedGuilds = computed(() => {
    const key = sortBy.value;
    const dir = sortDir.value === "asc" ? 1 : -1;
    const list = [...props.guilds];
    list.sort((a, b) => {
        const aMissing = isSortMetricMissing(a, key);
        const bMissing = isSortMetricMissing(b, key);
        if (aMissing !== bMissing) {
            return aMissing ? 1 : -1;
        }
        const va = sortMetricValue(a, key);
        const vb = sortMetricValue(b, key);
        if (typeof va === "string" && typeof vb === "string") {
            const cmp = va.localeCompare(vb);
            if (cmp !== 0) {
                return cmp * dir;
            }
        } else if (va !== vb) {
            return (Number(va) - Number(vb)) * dir;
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

const headerSummary = computed(() => {
    const total = props.guilds.length;
    const shown = filteredGuilds.value.length;
    const countLabel =
        searchQuery.value.trim().length > 0
            ? `${formatNumber(shown)} / ${formatNumber(total)}`
            : formatNumber(total);
    const parts = [props.range, `${countLabel} guilds`];
    if (typeof props.totalDictEntries === "number" && props.totalDictEntries > 0) {
        parts.push(`${formatNumber(props.totalDictEntries)} dict entries`);
    }
    return parts.join(" · ");
});

async function copyGuildId(guildId: string): Promise<void> {
    if (typeof navigator === "undefined" || !navigator.clipboard) {
        return;
    }
    try {
        await navigator.clipboard.writeText(guildId);
        copiedGuildId.value = guildId;
        if (copyResetTimer !== null) {
            clearTimeout(copyResetTimer);
        }
        copyResetTimer = setTimeout(() => {
            copiedGuildId.value = null;
            copyResetTimer = null;
        }, 1600);
    } catch {
        // Ignore clipboard denial in restricted environments.
    }
}

onBeforeUnmount(() => {
    if (copyResetTimer !== null) {
        clearTimeout(copyResetTimer);
        copyResetTimer = null;
    }
});

const sortableColumns: ReadonlyArray<{ key: GuildSortKey; label: string; isLast?: boolean }> = [
    { key: "requests", label: "Requests" },
    { key: "cache", label: "Cache" },
    { key: "audio", label: "Audio" },
    { key: "vc_time", label: "VC time" },
    { key: "dict", label: "Dict / Prefs" },
    { key: "last_active", label: "Last active", isLast: true },
];
</script>

<template>
    <section
        class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
            <div class="flex flex-wrap items-baseline gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">Guilds</h2>
                <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                    {{ headerSummary }}
                </span>
            </div>

            <UInput
                v-model="searchQuery"
                type="search"
                icon="i-ph-magnifying-glass"
                placeholder="Filter name or ID"
                aria-label="Filter guilds by name or ID"
                color="neutral"
                variant="outline"
                size="sm"
                class="w-full sm:w-56"
            />
        </div>

        <USkeleton v-if="pending" class="h-32 w-full rounded-lg" aria-hidden="true" />

        <AdminEmptyState
            v-else-if="filteredGuilds.length === 0"
            figure="sieve"
            figure-label="No matching guilds"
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
                        <th
                            v-for="col in sortableColumns"
                            :key="col.key"
                            :aria-sort="ariaSortFor(col.key)"
                            class="whitespace-nowrap pb-2.5 text-right font-medium"
                            :class="col.isLast ? '' : 'pr-4'"
                        >
                            <button
                                type="button"
                                class="inline-flex cursor-pointer items-center gap-1 rounded transition-colors duration-150 hover:text-neutral-950 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-900 dark:hover:text-white dark:focus-visible:ring-white"
                                :class="
                                    sortBy === col.key
                                        ? 'text-neutral-950 dark:text-white'
                                        : 'text-neutral-500 dark:text-neutral-400'
                                "
                                @click="toggleSort(col.key)"
                            >
                                <span>{{ col.label }}</span>
                                <UIcon
                                    v-if="sortBy === col.key"
                                    :name="sortDir === 'desc' ? 'i-ph-arrow-down' : 'i-ph-arrow-up'"
                                    class="size-3.5 shrink-0"
                                />
                            </button>
                        </th>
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
                                    <button
                                        type="button"
                                        class="group/id inline-flex cursor-pointer items-center gap-1 rounded text-[13px] tabular-nums text-neutral-500 transition-colors duration-150 hover:text-neutral-900 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-900 dark:text-neutral-400 dark:hover:text-neutral-100 dark:focus-visible:ring-white"
                                        :aria-label="
                                            copiedGuildId === g.guild_id
                                                ? `Copied guild ID ${g.guild_id}`
                                                : `Copy guild ID ${g.guild_id}`
                                        "
                                        @click="copyGuildId(g.guild_id)"
                                    >
                                        <span>
                                            {{
                                                copiedGuildId === g.guild_id ? "Copied" : g.guild_id
                                            }}
                                        </span>
                                        <UIcon
                                            :name="
                                                copiedGuildId === g.guild_id
                                                    ? 'i-ph-check'
                                                    : 'i-ph-copy'
                                            "
                                            class="size-3.5 shrink-0 opacity-0 transition-opacity duration-150 group-hover/id:opacity-100 group-focus-visible/id:opacity-100"
                                            :class="
                                                copiedGuildId === g.guild_id
                                                    ? 'opacity-100 text-emerald-600 dark:text-emerald-400'
                                                    : ''
                                            "
                                        />
                                    </button>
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
                            {{ g.requests > 0 ? formatPercent(g.cache_hit_rate) : "-" }}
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

        <span class="sr-only" aria-live="polite">
            {{ copiedGuildId ? `Copied guild ID ${copiedGuildId}` : "" }}
        </span>
    </section>
</template>
