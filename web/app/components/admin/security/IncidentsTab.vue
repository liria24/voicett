<script setup lang="ts">
import type {
    SecurityIncidentItem,
    SecurityIncidentStatus,
    SecurityIncidentStatusFilter,
} from "~~/shared/types/security";
import { formatNumber, formatRelativeTime } from "~~/shared/utils/format";

import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { severityBadgeColor } from "~/utils/security-styles";

defineProps<{
    incidents: SecurityIncidentItem[];
    selectedFilter: SecurityIncidentStatusFilter;
    filterOptions: readonly SegmentedOption<SecurityIncidentStatusFilter>[];
    pending: boolean;
    busyIds: ReadonlySet<number>;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    selectFilter: [filter: SecurityIncidentStatusFilter];
    updateIncident: [item: SecurityIncidentItem, status: SecurityIncidentStatus];
}>();
</script>

<template>
    <section
        class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
    >
        <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
            <div class="flex items-baseline gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Incidents
                </h2>
                <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                    {{ formatNumber(incidents.length) }}
                </span>
            </div>
            <ResponsiveSegmentedControl
                :model-value="selectedFilter"
                :options="filterOptions"
                label="Filter incident status"
                breakpoint="sm"
                select-class="w-[140px] bg-white dark:bg-neutral-950"
                @update:model-value="emit('selectFilter', $event)"
            />
        </div>

        <div v-if="pending" class="space-y-3" aria-hidden="true">
            <USkeleton class="h-24 w-full rounded-lg" />
            <USkeleton class="h-24 w-full rounded-lg" />
        </div>

        <AdminEmptyState
            v-else-if="incidents.length === 0"
            description="No security incidents match this filter."
            padding-class="py-12"
        />

        <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
            <li
                v-for="item in incidents"
                :key="item.id"
                class="flex flex-col justify-between gap-4 py-4 first:pt-1 last:pb-1 lg:flex-row lg:items-start [content-visibility:auto] [contain-intrinsic-size:120px]"
            >
                <div class="min-w-0 flex-1">
                    <div class="flex flex-wrap items-center gap-2 text-[12px]">
                        <UBadge
                            :color="severityBadgeColor(item.severity)"
                            variant="subtle"
                            size="xs"
                            class="uppercase"
                        >
                            {{ item.severity }}
                        </UBadge>
                        <UBadge color="neutral" variant="outline" size="xs">
                            {{ item.category }}
                        </UBadge>
                        <UBadge color="neutral" variant="soft" size="xs">
                            {{ item.status }}
                        </UBadge>
                        <span class="text-neutral-500 tabular-nums dark:text-neutral-400">
                            #{{ item.id }} · {{ item.occurrence_count }}x ·
                            {{ formatRelativeTime(item.last_seen_at, snapshotNowMs) }}
                        </span>
                    </div>

                    <p class="mt-2 text-[14px] font-medium text-neutral-950 dark:text-white">
                        {{ item.title }}
                    </p>
                    <p
                        class="mt-1 max-w-[75ch] text-[13px] leading-relaxed text-neutral-600 dark:text-neutral-400"
                    >
                        {{ item.description }}
                    </p>

                    <div
                        v-if="item.evidence && Object.keys(item.evidence).length > 0"
                        class="mt-2.5 flex flex-wrap gap-1.5"
                    >
                        <span
                            v-for="(val, key) in item.evidence"
                            :key="String(key)"
                            class="rounded border border-neutral-200 bg-neutral-50 px-2 py-0.5 font-mono text-[11px] text-neutral-700 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300"
                        >
                            {{ key }}={{ typeof val === "string" ? val : JSON.stringify(val) }}
                        </span>
                    </div>

                    <p
                        v-if="item.resolution_note"
                        class="mt-2 text-[12px] text-neutral-500 dark:text-neutral-400"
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
    </section>
</template>
