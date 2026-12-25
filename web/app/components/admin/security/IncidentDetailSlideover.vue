<script setup lang="ts">
import type { SecurityIncidentItem, SecurityIncidentStatus } from "~~/shared/types/security";
import { formatDateTime, formatRelativeTime } from "~~/shared/utils/format";
import {
    isPermanentSuppressionFingerprint,
    TEMPORARY_FP_SUPPRESSION_SECONDS,
} from "~~/shared/utils/security-suppression";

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
const suppressionLabel = computed(() => {
    if (!props.incident || props.incident.status !== "false_positive") {
        return null;
    }
    if (isPermanentSuppressionFingerprint(props.incident.fingerprint)) {
        return "Muted until reopened";
    }
    const anchorIso = props.incident.resolved_at ?? props.incident.first_seen_at;
    const anchorMs = Date.parse(anchorIso);
    const nowMs = props.snapshotNowMs ?? Date.now();
    if (
        Number.isFinite(anchorMs) &&
        (nowMs - anchorMs) / 1000 >= TEMPORARY_FP_SUPPRESSION_SECONDS
    ) {
        return "24h mute expired";
    }
    return "Muted 24h (reopens on escalation)";
});
</script>

<template>
    <USlideover
        v-model:open="open"
        side="right"
        :title="displayTitle || 'Incident details'"
        :description="incident ? formatSecurityCategory(incident.category) : undefined"
        :ui="{
            content: 'max-w-lg',
        }"
    >
        <template #header="{ close }">
            <div v-if="incident" class="flex w-full items-start justify-between gap-3">
                <div class="min-w-0 flex-1">
                    <div
                        class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                    >
                        <span
                            class="inline-flex items-center gap-1.5"
                            :class="securitySeverityTextClass(incident.severity)"
                        >
                            <span
                                class="size-1.5 rounded-full"
                                :class="securitySeverityDotClass(incident.severity)"
                            />
                            <span>{{ formatSecurityEventSeverity(incident.severity) }}</span>
                        </span>
                        <span aria-hidden="true">·</span>
                        <span>{{ formatSecurityCategory(incident.category) }}</span>
                        <span aria-hidden="true">·</span>
                        <span class="font-id text-[12px]/4">#{{ incident.id }}</span>
                    </div>
                    <h2
                        class="mt-1.5 text-[16px]/6 font-semibold tracking-[-0.01em] text-balance text-neutral-950 dark:text-white"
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
                    class="touch-target -me-2 -mt-1"
                    @click="close"
                />
            </div>
        </template>

        <template #body>
            <div v-if="incident" class="space-y-5">
                <div>
                    <h3 class="text-micro text-neutral-500 dark:text-neutral-400">Summary</h3>
                    <p
                        class="mt-2 max-w-[65ch] text-[14px] leading-relaxed text-pretty text-neutral-800 dark:text-neutral-200"
                    >
                        {{ incident.description }}
                    </p>
                </div>

                <div
                    v-if="evidenceEntries.length > 0"
                    class="border-t border-neutral-100 pt-5 dark:border-neutral-900"
                >
                    <h3 class="text-micro text-neutral-500 dark:text-neutral-400">Details</h3>
                    <dl class="mt-3 space-y-3 text-[13px]/5">
                        <div
                            v-for="entry in evidenceEntries"
                            :key="entry.key"
                            class="flex flex-col gap-1 sm:flex-row sm:items-baseline sm:justify-between sm:gap-4"
                        >
                            <dt class="shrink-0 text-neutral-500 dark:text-neutral-400">
                                {{ entry.label }}
                            </dt>
                            <dd
                                class="min-w-0 wrap-break-word text-neutral-900 sm:text-right dark:text-neutral-100"
                                :class="entry.mono ? 'font-id text-[12px]/5' : undefined"
                            >
                                <a
                                    v-if="entry.href"
                                    :href="entry.href"
                                    target="_blank"
                                    rel="noopener noreferrer"
                                    class="inline-flex max-w-full items-center gap-1 underline decoration-neutral-300 underline-offset-3 transition-colors hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:decoration-neutral-700 dark:hover:decoration-white dark:focus-visible:outline-white"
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
                    <h3 class="text-micro text-neutral-500 dark:text-neutral-400">Timeline</h3>
                    <dl class="mt-3 space-y-2.5 text-[13px]/5 tabular-nums">
                        <div class="flex items-baseline justify-between gap-4">
                            <dt class="text-neutral-500 dark:text-neutral-400">Status</dt>
                            <dd class="font-medium text-neutral-950 dark:text-white">
                                {{ formatIncidentStatus(incident.status) }}
                            </dd>
                        </div>
                        <div
                            v-if="suppressionLabel"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="shrink-0 text-neutral-500 dark:text-neutral-400">
                                Suppression
                            </dt>
                            <dd
                                class="min-w-0 wrap-break-word text-right text-neutral-700 dark:text-neutral-300"
                            >
                                {{ suppressionLabel }}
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
                        <div
                            v-if="incident.resolved_by"
                            class="flex items-baseline justify-between gap-4"
                        >
                            <dt class="shrink-0 text-neutral-500 dark:text-neutral-400">
                                Resolved by
                            </dt>
                            <dd
                                class="font-id min-w-0 wrap-break-word text-right text-[12px]/5 text-neutral-900 dark:text-neutral-100"
                            >
                                {{ incident.resolved_by }}
                            </dd>
                        </div>
                        <div class="flex flex-col gap-1 pt-1">
                            <dt class="text-neutral-500 dark:text-neutral-400">Fingerprint</dt>
                            <dd
                                class="font-id wrap-break-word text-[12px]/4 text-neutral-600 dark:text-neutral-400"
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
                    <h3 class="text-micro text-neutral-500 dark:text-neutral-400">
                        Resolution note
                    </h3>
                    <p
                        class="mt-2 max-w-[65ch] text-[13px]/5 leading-relaxed text-pretty text-neutral-700 dark:text-neutral-300"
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
                    @click="emit('updateIncident', incident, 'open')"
                />
            </div>
        </template>
    </USlideover>
</template>
