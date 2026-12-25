<script setup lang="ts">
import type { AdminOverviewResponse } from "~~/shared/types/voicett";
import { formatDurationSeconds, formatNumber } from "~~/shared/utils/format";

defineProps<{
    overview: AdminOverviewResponse | null;
}>();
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
                    <th class="pr-4">Guild</th>
                    <th class="pr-4 text-right">Members</th>
                    <th class="hidden pr-4 text-right sm:table-cell">Queue</th>
                    <th class="hidden pr-4 text-right sm:table-cell">VC chat</th>
                    <th class="text-right">Duration</th>
                </tr>
            </thead>
            <tbody>
                <tr v-for="sess in overview.active_sessions" :key="sess.guild_id">
                    <td class="py-3 pr-4">
                        <div class="flex items-center gap-2.5">
                            <UAvatar
                                :src="sess.guild_icon_url"
                                :alt="sess.guild_name"
                                size="xs"
                                loading="lazy"
                                decoding="async"
                            />
                            <span
                                class="max-w-44 truncate font-medium text-neutral-950 sm:max-w-56 dark:text-white"
                                :title="sess.guild_id"
                            >
                                {{ sess.guild_name }}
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
                        class="whitespace-nowrap py-3 text-right tabular-nums text-neutral-600 dark:text-neutral-300"
                    >
                        {{ formatDurationSeconds(sess.duration_seconds) }}
                    </td>
                </tr>
            </tbody>
        </AdminTable>
    </AdminCard>
</template>
