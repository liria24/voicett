<script setup lang="ts">
import type { SecurityEventItem } from "~~/shared/types/security";
import { formatDateTime, formatNumber } from "~~/shared/utils/format";

import { severityBadgeColor } from "~/utils/security-styles";

defineProps<{
    events: SecurityEventItem[];
}>();
</script>

<template>
    <section
        class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex items-baseline justify-between gap-2">
            <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                Recent security events
            </h2>
            <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                {{ formatNumber(events.length) }}
            </span>
        </div>

        <AdminEmptyState
            v-if="events.length === 0"
            description="No recorded security events yet."
            padding-class="py-10"
        />

        <div v-else class="overflow-x-auto">
            <table class="w-full text-left text-[13px]">
                <thead>
                    <tr
                        class="border-b border-neutral-200 text-[12px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                    >
                        <th class="pb-2 pr-3 font-medium">Time (UTC)</th>
                        <th class="pb-2 pr-3 font-medium">Severity</th>
                        <th class="pb-2 pr-3 font-medium">Source / Type</th>
                        <th class="pb-2 pr-3 font-medium">Origin</th>
                        <th class="pb-2 font-medium">Summary</th>
                    </tr>
                </thead>
                <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                    <tr v-for="ev in events" :key="ev.id">
                        <td
                            class="py-2.5 pr-3 whitespace-nowrap tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ formatDateTime(ev.occurred_at) }}
                        </td>
                        <td class="py-2.5 pr-3">
                            <UBadge
                                :color="severityBadgeColor(ev.severity)"
                                variant="subtle"
                                size="xs"
                            >
                                {{ ev.severity }}
                            </UBadge>
                        </td>
                        <td
                            class="py-2.5 pr-3 font-mono text-[12px] text-neutral-700 dark:text-neutral-300"
                        >
                            {{ ev.source }}:{{ ev.event_type }}
                        </td>
                        <td
                            class="py-2.5 pr-3 font-mono text-[12px] text-neutral-500 dark:text-neutral-400"
                        >
                            {{ [ev.ip_address, ev.country].filter(Boolean).join(" / ") || "-" }}
                        </td>
                        <td class="py-2.5 text-neutral-900 dark:text-neutral-100">
                            {{ ev.summary }}
                        </td>
                    </tr>
                </tbody>
            </table>
        </div>
    </section>
</template>
