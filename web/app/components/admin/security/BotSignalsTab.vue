<script setup lang="ts">
import type { GoAdminSecurityResponse, GoSecurityRecentEvent } from "~~/shared/types/security";
import type { ModerationBanTargetType } from "~~/shared/types/voicett";
import { formatNumber, formatRelativeTime } from "~~/shared/utils/format";

const props = defineProps<{
    botSecurity: GoAdminSecurityResponse | null;
    botSecurityError: string | null;
    loading: boolean;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    retry: [];
    banSubject: [payload: { targetType: ModerationBanTargetType; subjectKey: string }];
}>();

const PREFIX_TARGET_MAP: Record<
    string,
    { targetType: ModerationBanTargetType; shortLabel: string }
> = {
    dg_: { targetType: "discord_guild", shortLabel: "Ban guild" },
    du_: { targetType: "discord_user", shortLabel: "Ban user" },
    sa_: { targetType: "stream_account", shortLabel: "Ban account" },
    sc_: { targetType: "stream_source", shortLabel: "Ban channel" },
    sv_: { targetType: "stream_viewer", shortLabel: "Ban viewer" },
};

const PSEUDONYMOUS_KEY_RE = /^(dg|du|sa|sc|sv)_[0-9a-f]{16}$/;

interface QuickBanOption {
    targetType: ModerationBanTargetType;
    subjectKey: string;
    label: string;
}

function quickBanOptionsForEvent(ev: GoSecurityRecentEvent): QuickBanOption[] {
    const out: QuickBanOption[] = [];
    const seen = new Set<string>();
    for (const raw of [ev.actor, ev.target]) {
        const key = raw?.trim();
        if (!key || seen.has(key) || !PSEUDONYMOUS_KEY_RE.test(key)) {
            continue;
        }
        const entry = PREFIX_TARGET_MAP[key.slice(0, 3)];
        if (!entry) {
            continue;
        }
        seen.add(key);
        out.push({
            targetType: entry.targetType,
            subjectKey: key,
            label: entry.shortLabel,
        });
    }
    return out;
}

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
        { label: "Ban blocks", value: formatNumber(c.ban_blocked ?? 0) },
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
    <div class="flex flex-1 flex-col">
        <AdminFlushBanner
            v-if="botSecurityError"
            tone="warning"
            role="alert"
            :description="botSecurityError"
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
        </AdminFlushBanner>

        <div v-if="loading && !botSecurity" class="space-y-3 p-4 sm:p-6" aria-hidden="true">
            <USkeleton class="h-10 w-full rounded-lg" />
            <USkeleton class="h-44 w-full rounded-lg" />
        </div>

        <div
            v-else-if="botSecurity"
            class="grid flex-1 grid-cols-1 lg:grid-cols-2 lg:divide-x lg:divide-neutral-200 dark:lg:divide-neutral-800"
        >
            <div class="p-4 sm:p-6">
                <AdminTable>
                    <thead>
                        <tr>
                            <th scope="col" class="pr-4">Counter (since boot)</th>
                            <th scope="col" class="text-right">Value</th>
                        </tr>
                    </thead>
                    <tbody>
                        <tr v-for="row in botCounterRows" :key="row.label">
                            <td class="py-2.5 pr-4 text-neutral-700 dark:text-neutral-300">
                                {{ row.label }}
                            </td>
                            <td
                                class="whitespace-nowrap py-2.5 text-right font-medium tabular-nums text-neutral-950 dark:text-white"
                            >
                                {{ row.value }}
                            </td>
                        </tr>
                    </tbody>
                </AdminTable>
            </div>

            <div
                class="border-t border-neutral-200 p-4 sm:p-6 lg:border-t-0 dark:border-neutral-800"
            >
                <h3
                    class="text-micro border-b border-neutral-200 pb-2.5 text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                >
                    Recent runtime events (ring buffer)
                </h3>
                <AdminEmptyState
                    v-if="botSecurity.recent_events.length === 0"
                    figure="router"
                    figure-label="No runtime security signals"
                    description="No security signals recorded since boot."
                    padding-class="py-8"
                />
                <ul
                    v-else
                    class="divide-y divide-neutral-100 text-[13px]/5 dark:divide-neutral-900"
                >
                    <li
                        v-for="(ev, idx) in recentBotEvents"
                        :key="`${ev.timestamp}-${idx}`"
                        class="py-2.5 last:pb-0"
                    >
                        <div class="flex items-center justify-between gap-2">
                            <span class="font-id font-medium text-neutral-950 dark:text-white">
                                {{ ev.kind }}
                            </span>
                            <span
                                class="whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                {{ formatRelativeTime(ev.timestamp, snapshotNowMs) }}
                            </span>
                        </div>
                        <div class="mt-0.5 flex flex-wrap items-center justify-between gap-2">
                            <p
                                class="font-id min-w-0 flex-1 truncate text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                {{ [ev.target, ev.actor, ev.detail].filter(Boolean).join(" · ") }}
                            </p>
                            <div
                                v-if="quickBanOptionsForEvent(ev).length > 0"
                                class="flex shrink-0 items-center gap-1.5"
                            >
                                <UButton
                                    v-for="opt in quickBanOptionsForEvent(ev)"
                                    :key="opt.subjectKey"
                                    color="neutral"
                                    variant="outline"
                                    size="xs"
                                    :label="opt.label"
                                    :aria-label="`${opt.label} ${opt.subjectKey}`"
                                    @click="
                                        emit('banSubject', {
                                            targetType: opt.targetType,
                                            subjectKey: opt.subjectKey,
                                        })
                                    "
                                />
                            </div>
                        </div>
                    </li>
                </ul>
            </div>
        </div>

        <AdminEmptyState
            v-else
            figure="router"
            figure-label="Runtime bot signals unavailable"
            description="Runtime bot signals are currently unavailable."
            padding-class="py-12 px-4"
            retry-label="Retry"
            :retrying="loading"
            @retry="emit('retry')"
        />
    </div>
</template>
