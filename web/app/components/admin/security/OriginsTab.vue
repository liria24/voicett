<script setup lang="ts">
import type { SecurityKnownOriginItem } from "~~/shared/types/security";
import { formatRelativeTime } from "~~/shared/utils/format";

defineProps<{
    origins: SecurityKnownOriginItem[];
    busyKeys: ReadonlySet<string>;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    mutateOrigin: [origin: SecurityKnownOriginItem, action: "trust" | "untrust" | "delete"];
}>();
</script>

<template>
    <AdminEmptyState
        v-if="origins.length === 0"
        figure="dish"
        figure-label="No learned origins"
        description="No learned origins yet."
        padding-class="py-12"
    />

    <div v-else class="overflow-x-auto">
        <table class="w-full text-left text-[14px]">
            <thead>
                <tr
                    class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                >
                    <th class="pb-2.5 pr-4 font-medium">Kind</th>
                    <th class="pb-2.5 pr-4 font-medium">Value</th>
                    <th class="pb-2.5 pr-4 font-medium">Seen</th>
                    <th class="pb-2.5 pr-4 font-medium">Status</th>
                    <th class="pb-2.5 text-right font-medium">Action</th>
                </tr>
            </thead>
            <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <tr v-for="origin in origins" :key="`${origin.kind}:${origin.value}`">
                    <td
                        class="whitespace-nowrap py-3 pr-4 font-mono text-[13px] text-neutral-600 dark:text-neutral-300"
                    >
                        {{ origin.kind }}
                    </td>
                    <td
                        class="max-w-xs truncate py-3 pr-4 font-mono text-[13px] text-neutral-950 dark:text-white"
                        :title="origin.value"
                    >
                        {{ origin.value }}
                    </td>
                    <td
                        class="whitespace-nowrap py-3 pr-4 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ origin.seen_count }}x ·
                        {{ formatRelativeTime(origin.last_seen_at, snapshotNowMs) }}
                    </td>
                    <td class="whitespace-nowrap py-3 pr-4 text-[13px]">
                        <span class="inline-flex items-center gap-1.5">
                            <span
                                class="h-1.5 w-1.5 rounded-full"
                                :class="
                                    origin.trusted
                                        ? 'bg-emerald-500'
                                        : 'bg-neutral-400 dark:bg-neutral-600'
                                "
                            />
                            <span
                                :class="
                                    origin.trusted
                                        ? 'font-medium text-neutral-950 dark:text-white'
                                        : 'text-neutral-500 dark:text-neutral-400'
                                "
                            >
                                {{ origin.trusted ? "Trusted" : "Observed" }}
                            </span>
                        </span>
                    </td>
                    <td class="whitespace-nowrap py-3 text-right">
                        <UButton
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            :label="origin.trusted ? 'Untrust' : 'Trust'"
                            :loading="busyKeys.has(`${origin.kind}:${origin.value}`)"
                            @click="
                                emit('mutateOrigin', origin, origin.trusted ? 'untrust' : 'trust')
                            "
                        />
                        <UButton
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            label="Remove"
                            :loading="busyKeys.has(`${origin.kind}:${origin.value}`)"
                            @click="emit('mutateOrigin', origin, 'delete')"
                        />
                    </td>
                </tr>
            </tbody>
        </table>
    </div>
</template>
