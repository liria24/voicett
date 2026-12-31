<script setup lang="ts">
import type { AdminOverviewResponse } from "~~/shared/types/voicett";
import { formatDurationSeconds, formatNumber } from "~~/shared/utils/format";

defineProps<{
    overview: AdminOverviewResponse | null;
}>();

const emit = defineEmits<{
    banGuild: [guildKey: string];
}>();

const { copiedKey, copy: copyToClipboard } = useTimedClipboard(1_600);
</script>

<template>
    <AdminCard
        title="Active sessions"
        :meta="overview ? formatNumber(overview.active_sessions.length) : '-'"
        class="mt-6"
    >
        <div v-if="!overview" class="space-y-2.5 py-2" aria-hidden="true">
            <USkeleton class="h-8 w-full rounded" />
            <USkeleton class="h-8 w-full rounded" />
        </div>

        <AdminEmptyState
            v-else-if="overview.active_sessions.length === 0"
            figure="plug"
            figure-label="No active voice sessions"
            description="No active voice sessions."
            padding-class="py-8"
        />

        <AdminTable v-else>
            <thead>
                <tr>
                    <th scope="col" class="pr-4">Guild key</th>
                    <th scope="col" class="pr-4 text-right">Members</th>
                    <th scope="col" class="hidden pr-4 text-right sm:table-cell">Queue</th>
                    <th scope="col" class="hidden pr-4 text-right sm:table-cell">VC chat</th>
                    <th scope="col" class="pr-4 text-right">Duration</th>
                    <th scope="col" class="text-right">Action</th>
                </tr>
            </thead>
            <tbody>
                <tr v-for="sess in overview.active_sessions" :key="sess.guild_key">
                    <td class="py-3 pr-4">
                        <div class="flex items-center gap-2">
                            <button
                                type="button"
                                class="font-id group/id inline-flex cursor-pointer items-center gap-1 rounded text-[13px]/5 font-medium text-neutral-950 transition-colors hover:text-neutral-700 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:hover:text-neutral-300 dark:focus-visible:outline-white"
                                :aria-label="
                                    copiedKey === sess.guild_key
                                        ? `Copied guild key ${sess.guild_key}`
                                        : `Copy guild key ${sess.guild_key}`
                                "
                                @click="copyToClipboard(sess.guild_key, sess.guild_key)"
                            >
                                <span>
                                    {{ copiedKey === sess.guild_key ? "Copied" : sess.guild_key }}
                                </span>
                                <UIcon
                                    :name="
                                        copiedKey === sess.guild_key ? 'i-ph-check' : 'i-ph-copy'
                                    "
                                    class="size-3.5 shrink-0 opacity-0 transition-opacity group-hover/id:opacity-100 group-focus-visible/id:opacity-100"
                                    :class="copiedKey === sess.guild_key ? 'opacity-100' : ''"
                                />
                            </button>
                            <span
                                v-if="sess.banned"
                                class="rounded border border-neutral-300 px-1.5 py-px text-[11px]/4 text-neutral-600 dark:border-neutral-700 dark:text-neutral-300"
                            >
                                Banned
                            </span>
                        </div>
                    </td>
                    <td class="whitespace-nowrap py-3 pr-4 text-right tabular-nums">
                        {{ sess.member_count }}
                    </td>
                    <td
                        class="hidden whitespace-nowrap py-3 pr-4 text-right tabular-nums sm:table-cell"
                    >
                        {{ sess.queue_depth }}
                    </td>
                    <td
                        class="hidden whitespace-nowrap py-3 pr-4 text-right text-[13px]/5 sm:table-cell"
                        :class="
                            sess.auto_read_vc_chat
                                ? 'text-neutral-950 dark:text-white'
                                : 'text-neutral-500 dark:text-neutral-400'
                        "
                    >
                        {{ sess.auto_read_vc_chat ? "On" : "Off" }}
                    </td>
                    <td
                        class="whitespace-nowrap py-3 pr-4 text-right tabular-nums text-neutral-600 dark:text-neutral-300"
                    >
                        {{ formatDurationSeconds(sess.duration_seconds) }}
                    </td>
                    <td class="whitespace-nowrap py-3 text-right">
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="xs"
                            label="Ban"
                            :aria-label="`Ban guild ${sess.guild_key}`"
                            @click="emit('banGuild', sess.guild_key)"
                        />
                    </td>
                </tr>
            </tbody>
        </AdminTable>

        <span class="sr-only" aria-live="polite">
            {{ copiedKey ? `Copied guild key ${copiedKey}` : "" }}
        </span>
    </AdminCard>
</template>
