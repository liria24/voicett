<script setup lang="ts">
import type { AdminOverviewResponse } from "~~/shared/types/voicett";
import { formatDurationSeconds, formatNumber } from "~~/shared/utils/format";

defineProps<{
    overview: AdminOverviewResponse | null;
}>();
</script>

<template>
    <section
        class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex items-baseline justify-between gap-2">
            <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                Active sessions
            </h2>
            <span class="text-[13px] text-neutral-500 tabular-nums dark:text-neutral-400">
                {{ overview ? formatNumber(overview.active_sessions.length) : "-" }}
            </span>
        </div>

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

        <div v-else class="overflow-x-auto">
            <table class="w-full text-left text-[14px]">
                <thead>
                    <tr
                        class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                    >
                        <th class="pb-2.5 pr-4 font-medium">Guild</th>
                        <th class="whitespace-nowrap pb-2.5 pr-4 text-right font-medium">
                            Members
                        </th>
                        <th
                            class="hidden whitespace-nowrap pb-2.5 pr-4 text-right font-medium sm:table-cell"
                        >
                            Queue
                        </th>
                        <th
                            class="hidden whitespace-nowrap pb-2.5 pr-4 text-right font-medium sm:table-cell"
                        >
                            VC chat
                        </th>
                        <th class="whitespace-nowrap pb-2.5 text-right font-medium">Duration</th>
                    </tr>
                </thead>
                <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                    <tr v-for="sess in overview.active_sessions" :key="sess.guild_id">
                        <td class="py-3 pr-4">
                            <div class="flex items-center gap-2.5">
                                <UAvatar
                                    :src="sess.guild_icon_url"
                                    :alt="sess.guild_name"
                                    size="xs"
                                    loading="lazy"
                                    decoding="async"
                                    class="ring-1 ring-neutral-200 dark:ring-neutral-800"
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
                            class="hidden whitespace-nowrap py-3 pr-4 text-right text-[13px] sm:table-cell"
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
            </table>
        </div>
    </section>
</template>
