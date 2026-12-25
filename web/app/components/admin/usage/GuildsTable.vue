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
    <AdminCard title="Guilds" :subtitle="headerSummary" stack-actions-below-sm class="mt-6 flex-1">
        <template #actions>
            <UInput
                v-model="searchQuery"
                type="search"
                icon="i-ph-magnifying-glass"
                placeholder="Filter name or ID"
                aria-label="Filter guilds by name or ID"
                color="neutral"
                variant="outline"
                size="sm"
                class="w-full @sm:w-56"
            />
        </template>

        <USkeleton v-if="pending" class="h-32 w-full rounded-lg" aria-hidden="true" />

        <AdminEmptyState
            v-else-if="filteredGuilds.length === 0"
            figure="sieve"
            figure-label="No matching guilds"
            description="No matching guilds."
            padding-class="py-8"
        >
            <template v-if="searchQuery.trim().length > 0" #actions>
                <UButton
                    color="neutral"
                    variant="outline"
                    size="sm"
                    label="Clear filter"
                    class="bg-white dark:bg-neutral-950"
                    @click="searchQuery = ''"
                />
            </template>
        </AdminEmptyState>

        <AdminTable v-else>
            <thead>
                <tr>
                    <th class="pr-4">Guild</th>
                    <th class="pr-4">Engine</th>
                    <th
                        v-for="col in sortableColumns"
                        :key="col.key"
                        :aria-sort="ariaSortFor(col.key)"
                        class="text-right"
                        :class="col.isLast ? '' : 'pr-4'"
                    >
                        <button
                            type="button"
                            class="inline-flex cursor-pointer items-center gap-1 rounded uppercase transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:hover:text-white dark:focus-visible:outline-white"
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
            <tbody>
                <tr v-for="g in filteredGuilds" :key="g.guild_id">
                    <td class="py-3 pr-4">
                        <div class="flex items-center gap-2.5">
                            <UAvatar
                                :src="g.icon_url"
                                :alt="g.name"
                                size="xs"
                                loading="lazy"
                                decoding="async"
                                class="shrink-0"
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
                                            class="size-1.5 shrink-0 rounded-full bg-emerald-500"
                                        />
                                    </UTooltip>
                                </div>
                                <button
                                    type="button"
                                    class="font-id group/id inline-flex cursor-pointer items-center gap-1 rounded text-[12px]/4 text-neutral-500 transition-colors hover:text-neutral-900 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:hover:text-neutral-100 dark:focus-visible:outline-white"
                                    :aria-label="
                                        copiedGuildId === g.guild_id
                                            ? `Copied guild ID ${g.guild_id}`
                                            : `Copy guild ID ${g.guild_id}`
                                    "
                                    @click="copyGuildId(g.guild_id)"
                                >
                                    <span>
                                        {{ copiedGuildId === g.guild_id ? "Copied" : g.guild_id }}
                                    </span>
                                    <UIcon
                                        :name="
                                            copiedGuildId === g.guild_id
                                                ? 'i-ph-check'
                                                : 'i-ph-copy'
                                        "
                                        class="size-3.5 shrink-0 opacity-0 transition-opacity group-hover/id:opacity-100 group-focus-visible/id:opacity-100"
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
                        class="whitespace-nowrap py-3 pr-4 text-[13px]/5 text-neutral-600 dark:text-neutral-300"
                    >
                        {{ formatProviderName(g.default_provider) }}
                    </td>
                    <td class="whitespace-nowrap py-3 pr-4 text-right tabular-nums">
                        <span class="font-medium text-neutral-950 dark:text-white">
                            {{ formatNumber(g.requests) }}
                        </span>
                        <span
                            v-if="g.errors > 0"
                            class="ml-1.5 text-[13px]/5 text-rose-600 dark:text-rose-400"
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
                        class="whitespace-nowrap py-3 text-right text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ g.last_active_day || "-" }}
                    </td>
                </tr>
            </tbody>
        </AdminTable>

        <span class="sr-only" aria-live="polite">
            {{ copiedGuildId ? `Copied guild ID ${copiedGuildId}` : "" }}
        </span>
    </AdminCard>
</template>
