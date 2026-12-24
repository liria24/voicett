<script setup lang="ts">
import type { SecurityKnownOriginItem } from "~~/shared/types/security";
import { formatRelativeTime } from "~~/shared/utils/format";

defineProps<{
    origins: SecurityKnownOriginItem[];
    baselineInitialized: boolean;
    busyKeys: ReadonlySet<string>;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    mutateOrigin: [origin: SecurityKnownOriginItem, action: "trust" | "untrust" | "delete"];
}>();
</script>

<template>
    <section
        class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex items-baseline justify-between gap-2">
            <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                Known owner &amp; OAuth origins
            </h2>
            <span class="text-[13px] text-neutral-500 dark:text-neutral-400">
                Baseline: {{ baselineInitialized ? "Initialized" : "Pending first Cron" }}
            </span>
        </div>

        <AdminEmptyState
            v-if="origins.length === 0"
            description="No learned origins yet."
            padding-class="py-10"
        />

        <div v-else class="overflow-x-auto">
            <table class="w-full text-left text-[13px]">
                <thead>
                    <tr
                        class="border-b border-neutral-200 text-[12px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                    >
                        <th class="pb-2 pr-3 font-medium">Kind</th>
                        <th class="pb-2 pr-3 font-medium">Value</th>
                        <th class="pb-2 pr-3 font-medium">Seen</th>
                        <th class="pb-2 pr-3 font-medium">Status</th>
                        <th class="pb-2 text-right font-medium">Action</th>
                    </tr>
                </thead>
                <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                    <tr v-for="origin in origins" :key="`${origin.kind}:${origin.value}`">
                        <td
                            class="py-2.5 pr-3 font-mono text-[12px] text-neutral-600 dark:text-neutral-400"
                        >
                            {{ origin.kind }}
                        </td>
                        <td
                            class="max-w-xs truncate py-2.5 pr-3 font-mono text-[12px] text-neutral-900 dark:text-neutral-100"
                            :title="origin.value"
                        >
                            {{ origin.value }}
                        </td>
                        <td
                            class="py-2.5 pr-3 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ origin.seen_count }}x ·
                            {{ formatRelativeTime(origin.last_seen_at, snapshotNowMs) }}
                        </td>
                        <td class="py-2.5 pr-3">
                            <UBadge
                                :color="origin.trusted ? 'success' : 'neutral'"
                                variant="subtle"
                                size="xs"
                            >
                                {{ origin.trusted ? "Trusted" : "Observed" }}
                            </UBadge>
                        </td>
                        <td class="py-2.5 text-right whitespace-nowrap">
                            <UButton
                                color="neutral"
                                variant="ghost"
                                size="xs"
                                :label="origin.trusted ? 'Untrust' : 'Trust'"
                                :loading="busyKeys.has(`${origin.kind}:${origin.value}`)"
                                @click="
                                    emit(
                                        'mutateOrigin',
                                        origin,
                                        origin.trusted ? 'untrust' : 'trust',
                                    )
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
    </section>
</template>
