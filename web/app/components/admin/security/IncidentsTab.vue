<script setup lang="ts">
import type { SecurityIncidentItem, SecurityIncidentStatus } from "~~/shared/types/security";
import { formatRelativeTime } from "~~/shared/utils/format";

import {
    formatIncidentStatus,
    formatSecurityCategory,
    formatSecurityEventSeverity,
    securitySeverityDotClass,
    securitySeverityTextClass,
} from "~/utils/security-styles";

defineProps<{
    incidents: SecurityIncidentItem[];
    pending: boolean;
    busyIds: ReadonlySet<number>;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    updateIncident: [item: SecurityIncidentItem, status: SecurityIncidentStatus];
}>();

function formatEvidenceValue(val: unknown): string {
    return typeof val === "string" ? val : JSON.stringify(val);
}
</script>

<template>
    <div v-if="pending" class="space-y-3" aria-hidden="true">
        <USkeleton class="h-24 w-full rounded-lg" />
        <USkeleton class="h-24 w-full rounded-lg" />
    </div>

    <AdminEmptyState
        v-else-if="incidents.length === 0"
        description="No security incidents match this filter."
        padding-class="py-16"
    />

    <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
        <li
            v-for="item in incidents"
            :key="item.id"
            class="flex flex-col justify-between gap-4 py-4 first:pt-0.5 last:pb-0.5 lg:flex-row lg:items-start [content-visibility:auto] [contain-intrinsic-size:120px]"
        >
            <div class="min-w-0 flex-1">
                <div
                    class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px] text-neutral-500 dark:text-neutral-400"
                >
                    <span
                        class="inline-flex shrink-0 items-center gap-1.5"
                        :class="securitySeverityTextClass(item.severity)"
                    >
                        <span
                            class="h-1.5 w-1.5 rounded-full"
                            :class="securitySeverityDotClass(item.severity)"
                        />
                        <span>{{ formatSecurityEventSeverity(item.severity) }}</span>
                    </span>
                    <span aria-hidden="true">·</span>
                    <span class="text-neutral-700 dark:text-neutral-300">
                        {{ formatSecurityCategory(item.category) }}
                    </span>
                    <span aria-hidden="true">·</span>
                    <span>{{ formatIncidentStatus(item.status) }}</span>
                    <span aria-hidden="true">·</span>
                    <span class="tabular-nums">
                        #{{ item.id }} · {{ item.occurrence_count }}x ·
                        {{ formatRelativeTime(item.last_seen_at, snapshotNowMs) }}
                    </span>
                </div>

                <p class="mt-1.5 text-[14px] font-medium text-neutral-950 dark:text-white">
                    {{ item.title }}
                </p>
                <p
                    class="mt-1 max-w-[65ch] text-[13px] leading-relaxed text-neutral-600 dark:text-neutral-300"
                >
                    {{ item.description }}
                </p>

                <dl
                    v-if="item.evidence && Object.keys(item.evidence).length > 0"
                    class="mt-2.5 flex flex-wrap gap-x-4 gap-y-1 text-[13px]"
                >
                    <div
                        v-for="(val, key) in item.evidence"
                        :key="String(key)"
                        class="inline-flex min-w-0 items-baseline gap-1.5"
                    >
                        <dt class="text-neutral-500 dark:text-neutral-400">{{ key }}:</dt>
                        <dd class="truncate font-mono text-neutral-800 dark:text-neutral-200">
                            {{ formatEvidenceValue(val) }}
                        </dd>
                    </div>
                </dl>

                <p
                    v-if="item.resolution_note"
                    class="mt-2 text-[13px] text-neutral-500 dark:text-neutral-400"
                >
                    Note: {{ item.resolution_note }}
                </p>
            </div>

            <div class="flex shrink-0 flex-wrap items-center gap-1.5">
                <UButton
                    v-if="item.status === 'open'"
                    color="neutral"
                    variant="outline"
                    size="xs"
                    label="Acknowledge"
                    :loading="busyIds.has(item.id)"
                    class="bg-white dark:bg-neutral-950"
                    @click="emit('updateIncident', item, 'acknowledged')"
                />
                <UButton
                    v-if="item.status !== 'resolved'"
                    color="neutral"
                    variant="outline"
                    size="xs"
                    label="Resolve"
                    :loading="busyIds.has(item.id)"
                    class="bg-white dark:bg-neutral-950"
                    @click="emit('updateIncident', item, 'resolved')"
                />
                <UButton
                    v-if="item.status !== 'false_positive'"
                    color="neutral"
                    variant="ghost"
                    size="xs"
                    label="False positive"
                    :loading="busyIds.has(item.id)"
                    @click="emit('updateIncident', item, 'false_positive')"
                />
                <UButton
                    v-if="item.status === 'resolved' || item.status === 'false_positive'"
                    color="neutral"
                    variant="ghost"
                    size="xs"
                    label="Reopen"
                    :loading="busyIds.has(item.id)"
                    @click="emit('updateIncident', item, 'open')"
                />
            </div>
        </li>
    </ul>
</template>
