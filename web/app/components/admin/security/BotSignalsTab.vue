<script setup lang="ts">
import type { GoAdminSecurityResponse } from "~~/shared/types/security";
import { formatRelativeTime } from "~~/shared/utils/format";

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
        { label: "HTTP Auth Failures (401)", value: c.http_auth_failures },
        { label: "HTTP Static Bearer Uses", value: c.http_static_bearer_uses },
        { label: "HTTP 404 Probes", value: c.http_not_found_probes },
        { label: "DM Interactions Rejected", value: c.dm_rejected },
        { label: "Permission Denied", value: c.permission_denied },
        { label: "/feedback Cooldown Hits", value: c.feedback_cooldown_hits },
        { label: "Invalid Regex Attempts", value: c.dict_invalid_regex },
        { label: "Dictionary Mutations", value: c.dict_mutations },
        { label: "Guild Joins / Leaves", value: `${c.guild_joins} / ${c.guild_leaves}` },
        { label: "TTS Enqueue Errors", value: c.tts_enqueue_errors },
    ];
});

const recentBotEvents = computed(() => (props.botSecurity?.recent_events ?? []).slice(0, 20));
</script>

<template>
    <section
        class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex items-baseline justify-between gap-2">
            <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                Go Bot &amp; Railway HTTP Runtime Signals
            </h2>
            <span class="font-mono text-[12px] text-neutral-500 dark:text-neutral-400">
                {{
                    botSecurity?.boot_id
                        ? `boot ${botSecurity.boot_id.slice(0, 8)}`
                        : loading
                          ? "loading..."
                          : "unavailable"
                }}
            </span>
        </div>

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
                <table class="w-full text-left text-[13px]">
                    <thead>
                        <tr
                            class="border-b border-neutral-200 text-[12px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                        >
                            <th class="pb-2 pr-3 font-medium">Counter (since boot)</th>
                            <th class="pb-2 text-right font-medium">Value</th>
                        </tr>
                    </thead>
                    <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <tr v-for="row in botCounterRows" :key="row.label">
                            <td class="py-2 pr-3 text-neutral-700 dark:text-neutral-300">
                                {{ row.label }}
                            </td>
                            <td
                                class="py-2 text-right font-mono tabular-nums text-neutral-950 dark:text-white"
                            >
                                {{ row.value }}
                            </td>
                        </tr>
                    </tbody>
                </table>
            </div>

            <div>
                <h3 class="mb-2 text-[12px] font-medium text-neutral-500 dark:text-neutral-400">
                    Recent Go runtime events (ring buffer)
                </h3>
                <AdminEmptyState
                    v-if="botSecurity.recent_events.length === 0"
                    description="No security signals recorded since boot."
                    padding-class="py-8"
                />
                <ul v-else class="divide-y divide-neutral-100 text-[12px] dark:divide-neutral-900">
                    <li
                        v-for="(ev, idx) in recentBotEvents"
                        :key="`${ev.timestamp}-${idx}`"
                        class="py-2"
                    >
                        <div class="flex items-center justify-between gap-2">
                            <span
                                class="font-mono font-medium text-neutral-900 dark:text-neutral-100"
                            >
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
            description="Runtime bot signals are currently unavailable."
            padding-class="py-10"
            retry-label="Retry"
            :retrying="loading"
            @retry="emit('retry')"
        />
    </section>
</template>
