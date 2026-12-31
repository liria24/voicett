<script setup lang="ts">
import type { ModerationBanItem, ModerationBanTargetType } from "~~/shared/types/voicett";
import { formatDateTime, formatRelativeTime } from "~~/shared/utils/format";

defineProps<{
    bans: ModerationBanItem[];
    loading: boolean;
    busyIds: ReadonlySet<number>;
    timeZone: string;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    add: [];
    remove: [item: ModerationBanItem];
}>();

const { copiedKey, copy: copyToClipboard } = useTimedClipboard(1_600);

function formatTargetType(t: ModerationBanTargetType): string {
    switch (t) {
        case "discord_guild":
            return "Discord guild";
        case "discord_user":
            return "Discord user";
        case "stream_account":
            return "Live TTS account";
        case "stream_source":
            return "Livestream channel";
        case "stream_viewer":
            return "Livestream viewer";
    }
}

function formatScope(scope: ModerationBanItem["scope"]): string {
    switch (scope) {
        case "feedback":
            return "/feedback";
        case "tts":
            return "TTS / commands";
        default:
            return "All";
    }
}
</script>

<template>
    <div class="flex flex-1 flex-col">
        <div v-if="loading && bans.length === 0" class="space-y-3 p-4 sm:p-6" aria-hidden="true">
            <USkeleton class="h-10 w-full rounded-lg" />
            <USkeleton class="h-24 w-full rounded-lg" />
        </div>

        <AdminEmptyState
            v-else-if="bans.length === 0"
            figure="padlock"
            figure-label="No active bans"
            description="No moderation bans match this filter."
            padding-class="py-12 px-4"
        >
            <template #actions>
                <UButton
                    color="neutral"
                    variant="outline"
                    size="sm"
                    icon="i-ph-prohibit"
                    label="Add ban"
                    @click="emit('add')"
                />
            </template>
        </AdminEmptyState>

        <div v-else class="p-4 sm:p-6">
            <AdminTable>
                <thead>
                    <tr>
                        <th scope="col" class="pr-4">Target</th>
                        <th scope="col" class="pr-4">Scope</th>
                        <th scope="col" class="pr-4">Expires</th>
                        <th scope="col" class="hidden pr-4 md:table-cell">Reason</th>
                        <th scope="col" class="hidden pr-4 lg:table-cell">Created</th>
                        <th scope="col" class="text-right">Action</th>
                    </tr>
                </thead>
                <tbody>
                    <tr v-for="item in bans" :key="item.id">
                        <td class="py-3 pr-4">
                            <div class="min-w-0">
                                <div
                                    class="flex items-center gap-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    <span>{{ formatTargetType(item.target_type) }}</span>
                                    <span
                                        v-if="item.expired"
                                        class="rounded border border-neutral-300 px-1 py-px text-[11px]/3.5 text-neutral-500 dark:border-neutral-700 dark:text-neutral-400"
                                    >
                                        Expired
                                    </span>
                                </div>
                                <button
                                    type="button"
                                    class="font-id group/id mt-0.5 inline-flex cursor-pointer items-center gap-1 rounded text-[13px]/5 font-medium text-neutral-950 transition-colors hover:text-neutral-700 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-white dark:hover:text-neutral-300 dark:focus-visible:outline-white"
                                    :aria-label="
                                        copiedKey === item.subject_key
                                            ? `Copied key ${item.subject_key}`
                                            : `Copy key ${item.subject_key}`
                                    "
                                    @click="copyToClipboard(item.subject_key, item.subject_key)"
                                >
                                    <span>
                                        {{
                                            copiedKey === item.subject_key
                                                ? "Copied"
                                                : item.subject_key
                                        }}
                                    </span>
                                    <UIcon
                                        :name="
                                            copiedKey === item.subject_key
                                                ? 'i-ph-check'
                                                : 'i-ph-copy'
                                        "
                                        class="size-3.5 shrink-0 opacity-0 transition-opacity group-hover/id:opacity-100 group-focus-visible/id:opacity-100"
                                        :class="copiedKey === item.subject_key ? 'opacity-100' : ''"
                                    />
                                </button>
                            </div>
                        </td>
                        <td
                            class="whitespace-nowrap py-3 pr-4 text-[13px]/5 text-neutral-700 dark:text-neutral-300"
                        >
                            {{ formatScope(item.scope) }}
                        </td>
                        <td
                            class="whitespace-nowrap py-3 pr-4 text-[13px]/5 tabular-nums text-neutral-600 dark:text-neutral-300"
                        >
                            <span
                                v-if="item.expires_at"
                                :title="formatDateTime(item.expires_at, timeZone)"
                            >
                                {{ formatDateTime(item.expires_at, timeZone) }}
                            </span>
                            <span v-else class="text-neutral-500 dark:text-neutral-400">
                                Permanent
                            </span>
                        </td>
                        <td
                            class="hidden max-w-64 truncate py-3 pr-4 text-[13px]/5 text-neutral-600 md:table-cell dark:text-neutral-300"
                            :title="item.reason || undefined"
                        >
                            {{ item.reason || "-" }}
                        </td>
                        <td
                            class="hidden whitespace-nowrap py-3 pr-4 text-[13px]/5 tabular-nums text-neutral-500 lg:table-cell dark:text-neutral-400"
                            :title="formatDateTime(item.created_at, timeZone)"
                        >
                            {{ formatRelativeTime(item.created_at, snapshotNowMs) }}
                        </td>
                        <td class="whitespace-nowrap py-3 text-right">
                            <UButton
                                color="neutral"
                                variant="outline"
                                size="xs"
                                label="Unban"
                                :aria-label="`Remove ban for ${item.subject_key}`"
                                :loading="busyIds.has(item.id)"
                                @click="emit('remove', item)"
                            />
                        </td>
                    </tr>
                </tbody>
            </AdminTable>

            <span class="sr-only" aria-live="polite">
                {{ copiedKey ? `Copied key ${copiedKey}` : "" }}
            </span>
        </div>
    </div>
</template>
