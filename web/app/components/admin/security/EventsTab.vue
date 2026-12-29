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
    emptyDescription?: string;
}>();
</script>

<template>
    <AdminEmptyState
        v-if="events.length === 0"
        figure="loupe"
        figure-label="No security events"
        :description="emptyDescription || 'No recorded security events yet.'"
        padding-class="py-12 px-4"
    />

    <div v-else class="px-4 py-3 sm:px-6">
        <AdminTable>
            <thead>
                <tr>
                    <th class="pr-4">Time ({{ timeZoneLabel }})</th>
                    <th class="pr-4">Severity</th>
                    <th class="pr-4">Source / Type</th>
                    <th class="pr-4">Origin</th>
                    <th>Summary</th>
                </tr>
            </thead>
            <tbody>
                <tr v-for="ev in events" :key="ev.id">
                    <td
                        class="whitespace-nowrap py-3 pr-4 text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ formatDateTime(ev.occurred_at, timeZone) }}
                    </td>
                    <td class="whitespace-nowrap py-3 pr-4 text-[13px]/5">
                        <span
                            class="inline-flex items-center gap-1.5"
                            :class="securitySeverityTextClass(ev.severity)"
                        >
                            <span
                                class="size-1.5 rounded-full"
                                :class="securitySeverityDotClass(ev.severity)"
                            />
                            <span>{{ formatSecurityEventSeverity(ev.severity) }}</span>
                        </span>
                    </td>
                    <td
                        class="font-id whitespace-nowrap py-3 pr-4 text-[12px]/5 text-neutral-700 dark:text-neutral-300"
                    >
                        {{ ev.source }}:{{ ev.event_type }}
                    </td>
                    <td
                        class="font-id whitespace-nowrap py-3 pr-4 text-[12px]/5 text-neutral-500 dark:text-neutral-400"
                    >
                        {{ [ev.ip_address, ev.country].filter(Boolean).join(" / ") || "-" }}
                    </td>
                    <td class="py-3 text-neutral-900 dark:text-neutral-100">
                        {{ ev.summary }}
                    </td>
                </tr>
            </tbody>
        </AdminTable>
    </div>
</template>
