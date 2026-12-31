<script setup lang="ts">
import type {
    SecurityIncidentItem,
    SecurityIncidentStatus,
    SecurityOwnerAssignee,
} from "~~/shared/types/security";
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
    incidentStatusAriaLabel,
    incidentStatusIcon,
    incidentStatusIconClass,
    normalizeIncidentTitle,
    securitySeverityBadgeClass,
} from "~/utils/security-styles";

const UNASSIGNED_VALUE = "__unassigned__";
const MAX_NOTE_LENGTH = 500;

export interface IncidentTriageUpdatePayload {
    id: number;
    status?: SecurityIncidentStatus;
    assignee_id?: string | null;
    resolution_note?: string;
}

const props = defineProps<{
    incident: SecurityIncidentItem;
    assignableOwners: readonly SecurityOwnerAssignee[];
    currentOwnerId: string | null;
    busy: boolean;
    timeZone: string;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    back: [];
    update: [payload: IncidentTriageUpdatePayload];
}>();

const noteDraft = ref(props.incident.resolution_note ?? "");

watch(
    () => [props.incident.id, props.incident.resolution_note] as const,
    ([nextId, nextNote], [prevId]) => {
        if (nextId !== prevId) {
            noteDraft.value = nextNote ?? "";
        } else if (nextNote !== undefined && noteDraft.value === "") {
            noteDraft.value = nextNote;
        }
    },
);

const displayTitle = computed(() => normalizeIncidentTitle(props.incident));
const evidenceEntries = computed(() => formatIncidentEvidenceEntries(props.incident.evidence));

const suppressionLabel = computed(() => {
    if (props.incident.status !== "dismissed") {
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

const assigneeItems = computed<Array<{ label: string; value: string }>>(() => {
    const items: Array<{ label: string; value: string }> = [
        { label: "Unassigned", value: UNASSIGNED_VALUE },
    ];
    const seen = new Set<string>();
    for (const owner of props.assignableOwners) {
        seen.add(owner.id);
        items.push({ label: owner.name, value: owner.id });
    }
    if (props.incident.assignee && !seen.has(props.incident.assignee.id)) {
        items.push({
            label: props.incident.assignee.name,
            value: props.incident.assignee.id,
        });
    }
    return items;
});

const selectedAssigneeValue = computed<string>({
    get: () => props.incident.assignee?.id ?? UNASSIGNED_VALUE,
    set: (val: string) => {
        const nextId = val === UNASSIGNED_VALUE ? null : val;
        const currentId = props.incident.assignee?.id ?? null;
        if (nextId === currentId || props.busy) {
            return;
        }
        emit("update", { id: props.incident.id, assignee_id: nextId });
    },
});

const canAssignToMe = computed(
    () =>
        Boolean(props.currentOwnerId) &&
        props.assignableOwners.some((o) => o.id === props.currentOwnerId) &&
        props.incident.assignee?.id !== props.currentOwnerId,
);

const trimmedNote = computed(() => noteDraft.value.trim());
const noteDirty = computed(
    () => trimmedNote.value !== (props.incident.resolution_note ?? "").trim(),
);
const noteOverLimit = computed(() => trimmedNote.value.length > MAX_NOTE_LENGTH);

function handleStatusAction(nextStatus: SecurityIncidentStatus): void {
    if (props.busy || noteOverLimit.value) {
        return;
    }
    const payload: IncidentTriageUpdatePayload = {
        id: props.incident.id,
        status: nextStatus,
    };
    if (nextStatus !== "open" && trimmedNote.value.length > 0) {
        payload.resolution_note = trimmedNote.value;
    }
    emit("update", payload);
}

function handleSaveNote(): void {
    if (props.busy || !noteDirty.value || noteOverLimit.value) {
        return;
    }
    emit("update", {
        id: props.incident.id,
        resolution_note: trimmedNote.value,
    });
}
</script>

<template>
    <div class="flex min-w-0 flex-1 flex-col justify-between p-5 sm:p-6">
        <div class="space-y-5">
            <div class="lg:hidden">
                <UButton
                    type="button"
                    color="neutral"
                    variant="ghost"
                    size="sm"
                    icon="i-ph-arrow-left"
                    label="Back to incidents"
                    class="-ms-2"
                    @click="emit('back')"
                />
            </div>

            <!-- Incident Header -->
            <div>
                <div
                    class="flex flex-wrap items-center gap-2 text-[12.5px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    <UTooltip :text="formatIncidentStatus(incident.status)">
                        <span
                            class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white"
                        >
                            <UIcon
                                :name="incidentStatusIcon(incident.status)"
                                class="size-4 shrink-0"
                                :class="incidentStatusIconClass(incident.status, incident.severity)"
                                :aria-label="
                                    incidentStatusAriaLabel(incident.status, incident.severity)
                                "
                            />
                            <span>{{ formatIncidentStatus(incident.status) }}</span>
                        </span>
                    </UTooltip>
                    <span
                        class="inline-flex items-center rounded-md border px-1.5 py-px font-mono text-[11px]/4 font-medium"
                        :class="securitySeverityBadgeClass(incident.severity)"
                    >
                        {{ formatSecurityEventSeverity(incident.severity) }}
                    </span>
                    <span aria-hidden="true">·</span>
                    <span>{{ formatSecurityCategory(incident.category) }}</span>
                    <span aria-hidden="true">·</span>
                    <span class="font-id text-[12px]/4">#{{ incident.id }}</span>
                </div>

                <h2
                    class="mt-2 text-[16px]/6 font-semibold tracking-tight text-balance text-neutral-950 dark:text-white"
                >
                    {{ displayTitle }}
                </h2>

                <p
                    class="mt-2 max-w-[65ch] text-[14px] leading-relaxed text-pretty text-neutral-700 dark:text-neutral-300"
                >
                    {{ incident.description }}
                </p>
            </div>

            <!-- Assignee Triage Bar -->
            <div class="border-t border-neutral-200 pt-4 dark:border-neutral-800">
                <div class="mb-2 flex items-center justify-between gap-2">
                    <label
                        :for="`incident-assignee-${incident.id}`"
                        class="text-micro text-neutral-500 dark:text-neutral-400"
                    >
                        Assignee
                    </label>
                    <div class="flex items-center gap-1.5">
                        <UButton
                            v-if="canAssignToMe && currentOwnerId"
                            type="button"
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            label="Assign to me"
                            :disabled="busy"
                            @click="
                                emit('update', {
                                    id: incident.id,
                                    assignee_id: currentOwnerId,
                                })
                            "
                        />
                        <UButton
                            v-if="incident.assignee"
                            type="button"
                            color="neutral"
                            variant="ghost"
                            size="xs"
                            label="Unassign"
                            :disabled="busy"
                            @click="
                                emit('update', {
                                    id: incident.id,
                                    assignee_id: null,
                                })
                            "
                        />
                    </div>
                </div>

                <div class="flex items-center gap-2.5">
                    <UAvatar
                        v-if="incident.assignee"
                        :src="incident.assignee.image"
                        :alt="incident.assignee.name"
                        size="xs"
                    />
                    <span
                        v-else
                        class="inline-flex size-6 shrink-0 items-center justify-center rounded-full border border-dashed border-neutral-300 text-neutral-400 dark:border-neutral-700 dark:text-neutral-500"
                        aria-hidden="true"
                    >
                        <UIcon name="i-ph-user" class="size-3.5" />
                    </span>
                    <USelect
                        :id="`incident-assignee-${incident.id}`"
                        v-model="selectedAssigneeValue"
                        :items="assigneeItems"
                        value-key="value"
                        label-key="label"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        :disabled="busy || assigneeItems.length <= 1"
                        class="min-w-0 flex-1 sm:max-w-xs"
                    />
                </div>
            </div>

            <!-- Structured Evidence Details -->
            <div
                v-if="evidenceEntries.length > 0"
                class="border-t border-neutral-200 pt-4 dark:border-neutral-800"
            >
                <h3 class="text-micro text-neutral-500 dark:text-neutral-400">Details</h3>
                <dl class="mt-2.5 space-y-2 text-[13px]/5">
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
                            :class="entry.mono ? 'font-id text-[12px]/5' : undefined"
                        >
                            <a
                                v-if="entry.href"
                                :href="entry.href"
                                target="_blank"
                                rel="noopener noreferrer"
                                class="inline-flex max-w-full items-center gap-1 underline decoration-neutral-300 underline-offset-3 transition-colors hover:decoration-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:decoration-neutral-700 dark:hover:decoration-white dark:focus-visible:outline-white"
                            >
                                <span class="truncate">{{ entry.linkLabel ?? entry.value }}</span>
                                <UIcon name="i-ph-arrow-up-right" class="size-3.5 shrink-0" />
                            </a>
                            <span v-else>{{ entry.value }}</span>
                        </dd>
                    </div>
                </dl>
            </div>

            <!-- Timeline -->
            <div class="border-t border-neutral-200 pt-4 dark:border-neutral-800">
                <h3 class="text-micro text-neutral-500 dark:text-neutral-400">Timeline</h3>
                <dl class="mt-2.5 space-y-2 text-[13px]/5 tabular-nums">
                    <div v-if="suppressionLabel" class="flex items-baseline justify-between gap-4">
                        <dt class="shrink-0 text-neutral-500 dark:text-neutral-400">Suppression</dt>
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
                        <dt class="text-neutral-500 dark:text-neutral-400">
                            {{ incident.status === "dismissed" ? "Dismissed" : "Resolved" }}
                        </dt>
                        <dd class="text-neutral-900 dark:text-neutral-100">
                            {{ formatDateTime(incident.resolved_at, timeZone) }}
                        </dd>
                    </div>
                    <div
                        v-if="incident.resolved_by"
                        class="flex items-baseline justify-between gap-4"
                    >
                        <dt class="shrink-0 text-neutral-500 dark:text-neutral-400">Closed by</dt>
                        <dd
                            class="font-id min-w-0 wrap-break-word text-right text-[12px]/5 text-neutral-900 dark:text-neutral-100"
                        >
                            {{ incident.resolved_by }}
                        </dd>
                    </div>
                    <div class="flex flex-col gap-0.5 pt-1">
                        <dt class="text-neutral-500 dark:text-neutral-400">Fingerprint</dt>
                        <dd
                            class="font-id wrap-break-word text-[12px]/4 text-neutral-600 dark:text-neutral-400"
                        >
                            {{ incident.fingerprint }}
                        </dd>
                    </div>
                </dl>
            </div>
        </div>

        <!-- Triage Note + Status Footer -->
        <div class="mt-6 space-y-3 border-t border-neutral-200 pt-4 dark:border-neutral-800">
            <div>
                <div class="mb-1.5 flex items-baseline justify-between gap-2">
                    <label
                        :for="`incident-note-${incident.id}`"
                        class="text-[12px]/4 font-medium text-neutral-700 dark:text-neutral-300"
                    >
                        Resolution note
                        <span class="font-normal text-neutral-500 dark:text-neutral-400">
                            (optional)
                        </span>
                    </label>
                    <span
                        class="text-[11px]/4 tabular-nums"
                        :class="
                            noteOverLimit
                                ? 'font-medium text-rose-600 dark:text-rose-400'
                                : 'text-neutral-500 dark:text-neutral-400'
                        "
                    >
                        {{ trimmedNote.length }} / {{ MAX_NOTE_LENGTH }}
                    </span>
                </div>
                <UTextarea
                    :id="`incident-note-${incident.id}`"
                    v-model="noteDraft"
                    :rows="2"
                    size="sm"
                    :disabled="busy"
                    :aria-invalid="noteOverLimit ? 'true' : undefined"
                    placeholder="Record investigation findings or reason for closing..."
                    class="w-full"
                />
            </div>

            <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="flex flex-wrap items-center gap-2">
                    <template v-if="incident.status === 'open'">
                        <UButton
                            type="button"
                            color="primary"
                            variant="solid"
                            size="sm"
                            icon="i-ph-check-circle"
                            label="Resolve"
                            :loading="busy"
                            :disabled="noteOverLimit"
                            @click="handleStatusAction('resolved')"
                        />
                        <UButton
                            type="button"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-prohibit"
                            label="Dismiss"
                            :loading="busy"
                            :disabled="noteOverLimit"
                            @click="handleStatusAction('dismissed')"
                        />
                    </template>
                    <template v-else>
                        <UButton
                            type="button"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-arrow-counter-clockwise"
                            label="Reopen"
                            :loading="busy"
                            @click="handleStatusAction('open')"
                        />
                        <UButton
                            v-if="incident.status === 'dismissed'"
                            type="button"
                            color="neutral"
                            variant="ghost"
                            size="sm"
                            icon="i-ph-check-circle"
                            label="Mark resolved"
                            :loading="busy"
                            :disabled="noteOverLimit"
                            @click="handleStatusAction('resolved')"
                        />
                        <UButton
                            v-else
                            type="button"
                            color="neutral"
                            variant="ghost"
                            size="sm"
                            icon="i-ph-prohibit"
                            label="Dismiss"
                            :loading="busy"
                            :disabled="noteOverLimit"
                            @click="handleStatusAction('dismissed')"
                        />
                    </template>
                </div>

                <UButton
                    v-if="noteDirty"
                    type="button"
                    color="neutral"
                    variant="ghost"
                    size="sm"
                    label="Save note"
                    :loading="busy"
                    :disabled="noteOverLimit"
                    @click="handleSaveNote"
                />
            </div>
        </div>
    </div>
</template>
