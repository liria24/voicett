<script setup lang="ts">
import type { GoAdminSecurityResponse } from "~~/shared/types/security";
import { formatNumber, formatRelativeTime } from "~~/shared/utils/format";

const props = defineProps<{
    botSecurity: GoAdminSecurityResponse | null;
    botSecurityError: string | null;
    loading: boolean;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    retry: [];
}>();

const botCounterRows = computed(() => {
    const c = props.botSecurity?.counters;
    if (!c) {
        return [];
    }
    return [
        { label: "HTTP auth failures (401)", value: formatNumber(c.http_auth_failures) },
        { label: "HTTP static bearer uses", value: formatNumber(c.http_static_bearer_uses) },
        { label: "HTTP 404 probes", value: formatNumber(c.http_not_found_probes) },
        { label: "DM interactions rejected", value: formatNumber(c.dm_rejected) },
        { label: "Permission denied", value: formatNumber(c.permission_denied) },
        { label: "/feedback cooldown hits", value: formatNumber(c.feedback_cooldown_hits) },
        { label: "Invalid regex attempts", value: formatNumber(c.dict_invalid_regex) },
        { label: "Dictionary mutations", value: formatNumber(c.dict_mutations) },
        {
            label: "Guild joins / leaves",
            value: `${formatNumber(c.guild_joins)} / ${formatNumber(c.guild_leaves)}`,
        },
        { label: "TTS enqueue errors", value: formatNumber(c.tts_enqueue_errors) },
    ];
});

const recentBotEvents = computed(() => (props.botSecurity?.recent_events ?? []).slice(0, 20));
</script>

<template>
    <UAlert
        v-if="botSecurityError"
        color="warning"
        variant="subtle"
        :description="botSecurityError"
        class="mb-4"
    >
        <template #actions>
            <UButton
                color="neutral"
                variant="outline"
                size="xs"
                icon="i-ph-arrows-clockwise"
                label="Retry"
                :loading="loading"
                @click="emit('retry')"
            />
        </template>
    </UAlert>

    <div v-if="loading && !botSecurity" class="space-y-3" aria-hidden="true">
        <USkeleton class="h-10 w-full rounded-lg" />
        <USkeleton class="h-44 w-full rounded-lg" />
    </div>

    <div v-else-if="botSecurity" class="grid grid-cols-1 gap-6 lg:grid-cols-2">
        <div class="overflow-x-auto">
            <table class="w-full text-left text-[14px]">
                <thead>
                    <tr
                        class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                    >
                        <th class="pb-2.5 pr-4 font-medium">Counter (since boot)</th>
                        <th class="pb-2.5 text-right font-medium">Value</th>
                    </tr>
                </thead>
                <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                    <tr v-for="row in botCounterRows" :key="row.label">
                        <td class="py-2.5 pr-4 text-neutral-700 dark:text-neutral-300">
                            {{ row.label }}
                        </td>
                        <td
                            class="py-2.5 text-right font-medium tabular-nums text-neutral-950 dark:text-white"
                        >
                            {{ row.value }}
                        </td>
                    </tr>
                </tbody>
            </table>
        </div>

        <div>
            <h3 class="mb-2.5 text-[13px] font-medium text-neutral-500 dark:text-neutral-400">
                Recent runtime events (ring buffer)
            </h3>
            <AdminEmptyState
                v-if="botSecurity.recent_events.length === 0"
                figure="router"
                figure-label="No runtime security signals"
                description="No security signals recorded since boot."
                padding-class="py-8"
            />
            <ul v-else class="divide-y divide-neutral-100 text-[13px] dark:divide-neutral-900">
                <li
                    v-for="(ev, idx) in recentBotEvents"
                    :key="`${ev.timestamp}-${idx}`"
                    class="py-2.5"
                >
                    <div class="flex items-center justify-between gap-2">
                        <span class="font-mono font-medium text-neutral-950 dark:text-white">
                            {{ ev.kind }}
                        </span>
                        <span class="tabular-nums text-neutral-500 dark:text-neutral-400">
                            {{ formatRelativeTime(ev.timestamp, snapshotNowMs) }}
                        </span>
                    </div>
                    <p class="mt-0.5 truncate font-mono text-neutral-500 dark:text-neutral-400">
                        {{ [ev.target, ev.actor, ev.detail].filter(Boolean).join(" · ") }}
                    </p>
                </li>
            </ul>
        </div>
    </div>

    <AdminEmptyState
        v-else
        figure="router"
        figure-label="Runtime bot signals unavailable"
        description="Runtime bot signals are currently unavailable."
        padding-class="py-12"
        retry-label="Retry"
        :retrying="loading"
        @retry="emit('retry')"
    />
</template>
