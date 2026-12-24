<script setup lang="ts">
import type { SecurityIncidentItem, SecurityIncidentStatus } from "~~/shared/types/security";
import { formatDateTime, formatRelativeTime } from "~~/shared/utils/format";

import {
    formatIncidentEvidenceEntries,
    formatIncidentStatus,
    formatSecurityCategory,
    formatSecurityEventSeverity,
    normalizeIncidentTitle,
    securitySeverityDotClass,
    securitySeverityTextClass,
} from "~/utils/security-styles";

const props = defineProps<{
    incident: SecurityIncidentItem | null;
    busy: boolean;
    timeZone: string;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    close: [];
    updateIncident: [item: SecurityIncidentItem, status: SecurityIncidentStatus];
}>();

const open = computed({
    get: () => props.incident !== null,
    set: (val: boolean) => {
        if (!val) {
            emit("close");
        }
    },
});

const displayTitle = computed(() => (props.incident ? normalizeIncidentTitle(props.incident) : ""));
const evidenceEntries = computed(() => formatIncidentEvidenceEntries(props.incident?.evidence));
</script>

<template>
    <USlideover
        v-model:open="open"
        side="right"
        :title="displayTitle || 'Incident details'"
        :description="incident ? formatSecurityCategory(incident.category) : undefined"
        :ui="{
            content:
                'bg-white dark:bg-neutral-950 border-s border-neutral-200 dark:border-neutral-800 max-w-lg',
            header: 'border-b border-neutral-200 dark:border-neutral-800 px-5 py-4',
            body: 'px-5 py-5',
            footer: 'border-t border-neutral-200 dark:border-neutral-800 px-5 py-3.5',
        }"
    >
        <template #header="{ close }">
            <div v-if="incident" class="flex w-full items-start justify-between gap-3">
                <div class="min-w-0 flex-1">
                    <div
                        class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px] text-neutral-500 dark:text-neutral-400"
                    >
                        <span
                            class="inline-flex items-center gap-1.5"
                            :class="securitySeverityTextClass(incident.severity)"
                        >
                            <span
                                class="h-1.5 w-1.5 rounded-full"
                                :class="securitySeverityDotClass(incident.severity)"
                            />
                            <span>{{ formatSecurityEventSeverity(incident.severity) }}</span>
                        </span>
                        <span aria-hidden="true">·</span>
                        <span>{{ formatSecurityCategory(incident.category) }}</span>
                        <span aria-hidden="true">·</span>
                        <span class="tabular-nums">#{{ incident.id }}</span>
                    </div>
                    <h2
                        class="mt-1.5 text-[16px] font-semibold leading-snug tracking-[-0.01em] text-neutral-950 dark:text-white"
                    >
                        {{ displayTitle }}
                    </h2>
                </div>
                <UButton
                    icon="i-ph-x"
                    color="neutral"
                    variant="ghost"
                    size="sm"
                    square
                    aria-label="Close incident details"
                    @click="close"
                />
            </div>
        </template>

        <template #body>
            <div v-if="incident" class="space-y-6">
                <div>
                    <h3 class="text-[13px] font-medium text-neutral-500 dark:text-neutral-400">
                        Summary
                    </h3>
                    <p
                        class="mt-1.5 max-w-[65ch] text-[14px] leading-relaxed text-neutral-800 dark:text-neutral-200"
                    >
                        {{ incident.description }}
                    </p>
                </div>

                <div
                    v-if="evidenceEntries.length > 0"
                    class="border-t border-neutral-100 pt-5 dark:border-neutral-900"
                >
                    <h3 class="text-[13px] font-medium text-neutral-500 dark:text-neutral-400">
                        Details
                    </h3>
                    <dl class="mt-3 space-y-3 text-[13px]">
                        <div
                            v-for="entry in evidenceEntries"
                            :key="entry.key"
                            class="flex flex-col gap-0.5 sm:flex-row sm:items-baseline sm:justify-between sm:gap-4"
                        >
                            <dt class="shrink-0 text-neutral-500 dark:text-neutral-400">
                                {{ entry.label }}
                            </dt>
                            <dd
                                class="min-w-0 wrap-break-word text-neutral-900 sm:text-right dark:text-neutral-100"
                                :class="entry.mono ? 'font-mono' : undefined"
                            >
                                <a
                                    v-if="entry.href"
                                    :href="entry.href"
                                    target="_blank"
                                    rel="noopener noreferrer"
                                    class="inline-flex max-w-full items-center gap-1 underline decoration-neutral-400 underline-offset-3 transition-colors duration-150 hover:decoration-neutral-950 dark:decoration-neutral-600 dark:hover:decoration-white"
                                >
                                    <span class="truncate">{{
                                        entry.linkLabel ?? entry.value
                                    }}</span>
                                    <UIcon name="i-ph-arrow-up-right" class="size-3.5 shrink-0" />
                                </a>
                                <span v-else>{{ entry.value }}</span>
                            </dd>
                        </div>
                    </dl>
                </div>

                <div class="border-t border-neutral-100 pt-5 dark:border-neutral-900">
                    <h3 class="text-[13px] font-medium text-neutral-500 dark:text-neutral-400">
                        Timeline
                    </h3>
                    <dl class="mt-3 space-y-2.5 text-[13px] tabular-nums">
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Status</dt>
                            <dd class="font-medium text-neutral-950 dark:text-white">
                                {{ formatIncidentStatus(incident.status) }}
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Occurrences</dt>
                            <dd class="text-neutral-900 dark:text-neutral-100">
                                {{ incident.occurrence_count }}x
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Last seen</dt>
                            <dd class="text-neutral-900 dark:text-neutral-100">
                                {{ formatDateTime(incident.last_seen_at, timeZone) }}
                                <span class="text-neutral-500 dark:text-neutral-400">
                                    ({{ formatRelativeTime(incident.last_seen_at, snapshotNowMs) }})
                                </span>
                            </dd>
                        </div>
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">First seen</dt>
                            <dd class="text-neutral-900 dark:text-neutral-100">
                                {{ formatDateTime(incident.first_seen_at, timeZone) }}
                            </dd>
                        </div>
                        <div
                            v-if="incident.resolved_at"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="text-neutral-500 dark:text-neutral-400">Resolved</dt>
                            <dd class="text-neutral-900 dark:text-neutral-100">
                                {{ formatDateTime(incident.resolved_at, timeZone) }}
                            </dd>
                        </div>
                        <div class="flex flex-col gap-0.5 pt-1">
                            <dt class="text-neutral-500 dark:text-neutral-400">Fingerprint</dt>
                            <dd
                                class="wrap-break-word font-mono text-[12px] text-neutral-600 dark:text-neutral-400"
                            >
                                {{ incident.fingerprint }}
                            </dd>
                        </div>
                    </dl>
                </div>

                <div
                    v-if="incident.resolution_note"
                    class="border-t border-neutral-100 pt-5 dark:border-neutral-900"
                >
                    <h3 class="text-[13px] font-medium text-neutral-500 dark:text-neutral-400">
                        Resolution note
                    </h3>
                    <p
                        class="mt-1.5 max-w-[65ch] text-[13px] leading-relaxed text-neutral-700 dark:text-neutral-300"
                    >
                        {{ incident.resolution_note }}
                    </p>
                </div>
            </div>
        </template>

        <template #footer>
            <div v-if="incident" class="flex w-full flex-wrap items-center gap-2">
                <UButton
                    v-if="incident.status !== 'resolved'"
                    color="neutral"
                    variant="solid"
                    size="sm"
                    icon="i-ph-check"
                    label="Resolve"
                    :loading="busy"
                    @click="emit('updateIncident', incident, 'resolved')"
                />
                <UButton
                    v-if="incident.status === 'open'"
                    color="neutral"
                    variant="outline"
                    size="sm"
                    label="Acknowledge"
                    :loading="busy"
                    class="bg-white dark:bg-neutral-950"
                    @click="emit('updateIncident', incident, 'acknowledged')"
                />
                <UButton
                    v-if="incident.status !== 'false_positive'"
                    color="neutral"
                    variant="ghost"
                    size="sm"
                    label="False positive"
                    :loading="busy"
                    @click="emit('updateIncident', incident, 'false_positive')"
                />
                <UButton
                    v-if="incident.status === 'resolved' || incident.status === 'false_positive'"
                    color="neutral"
                    variant="outline"
                    size="sm"
                    icon="i-ph-arrow-counter-clockwise"
                    label="Reopen"
                    :loading="busy"
                    class="bg-white dark:bg-neutral-950"
                    @click="emit('updateIncident', incident, 'open')"
                />
            </div>
        </template>
    </USlideover>
</template>
