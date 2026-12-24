<script setup lang="ts">
import type { SecurityEventItem } from "~~/shared/types/security";
import { formatDateTime } from "~~/shared/utils/format";

import {
    formatSecurityEventSeverity,
    securitySeverityDotClass,
    securitySeverityTextClass,
} from "~/utils/security-styles";

defineProps<{
    events: SecurityEventItem[];
    timeZone: string;
    timeZoneLabel: string;
}>();
</script>

<template>
    <AdminEmptyState
        v-if="events.length === 0"
        figure="loupe"
        figure-label="No security events"
        description="No recorded security events yet."
        padding-class="py-12"
    />

    <div v-else class="overflow-x-auto">
        <table class="w-full text-left text-[14px]">
            <thead>
                <tr
                    class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                >
                    <th class="whitespace-nowrap pb-2.5 pr-4 font-medium">
                        Time ({{ timeZoneLabel }})
                    </th>
                    <th class="whitespace-nowrap pb-2.5 pr-4 font-medium">Severity</th>
                    <th class="whitespace-nowrap pb-2.5 pr-4 font-medium">Source / Type</th>
                    <th class="whitespace-nowrap pb-2.5 pr-4 font-medium">Origin</th>
                    <th class="pb-2.5 font-medium">Summary</th>
                </tr>
            </thead>
            <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <tr v-for="ev in events" :key="ev.id">
                    <td
                        class="whitespace-nowrap py-3 pr-4 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ formatDateTime(ev.occurred_at, timeZone) }}
                    </td>
                    <td class="whitespace-nowrap py-3 pr-4 text-[13px]">
                        <span
                            class="inline-flex items-center gap-1.5"
                            :class="securitySeverityTextClass(ev.severity)"
                        >
                            <span
                                class="h-1.5 w-1.5 rounded-full"
                                :class="securitySeverityDotClass(ev.severity)"
                            />
                            <span>{{ formatSecurityEventSeverity(ev.severity) }}</span>
                        </span>
                    </td>
                    <td
                        class="whitespace-nowrap py-3 pr-4 font-mono text-[13px] text-neutral-700 dark:text-neutral-300"
                    >
                        {{ ev.source }}:{{ ev.event_type }}
                    </td>
                    <td
                        class="whitespace-nowrap py-3 pr-4 font-mono text-[13px] text-neutral-500 dark:text-neutral-400"
                    >
                        {{ [ev.ip_address, ev.country].filter(Boolean).join(" / ") || "-" }}
                    </td>
                    <td class="py-3 text-neutral-900 dark:text-neutral-100">
                        {{ ev.summary }}
                    </td>
                </tr>
            </tbody>
        </table>
    </div>
</template>
