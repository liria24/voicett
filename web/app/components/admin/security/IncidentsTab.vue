<script setup lang="ts">
import type { SecurityIncidentItem, SecurityOwnerAssignee } from "~~/shared/types/security";
import { formatRelativeTime } from "~~/shared/utils/format";

import type { IncidentTriageUpdatePayload } from "~/components/admin/security/IncidentInspector.vue";
import {
    extractIncidentHighlights,
    formatSecurityCategory,
    incidentStatusAriaLabel,
    incidentStatusIcon,
    incidentStatusIconClass,
    normalizeIncidentTitle,
} from "~/utils/security-styles";

const props = defineProps<{
    incidents: SecurityIncidentItem[];
    selectedIncident: SecurityIncidentItem | null;
    assignableOwners: readonly SecurityOwnerAssignee[];
    currentOwnerId: string | null;
    busyIds: ReadonlySet<number>;
    pending: boolean;
    timeZone: string;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    select: [item: SecurityIncidentItem];
    update: [payload: IncidentTriageUpdatePayload];
}>();

const mobileDetailOpen = ref(false);

watch(
    () => props.incidents,
    (list) => {
        if (list.length === 0) {
            mobileDetailOpen.value = false;
        }
    },
);

function handleSelect(item: SecurityIncidentItem): void {
    emit("select", item);
    mobileDetailOpen.value = true;
}
</script>

<template>
    <div v-if="pending" class="space-y-3 p-4 sm:p-6" aria-hidden="true">
        <USkeleton class="h-14 w-full rounded-lg" />
        <USkeleton class="h-14 w-full rounded-lg" />
        <USkeleton class="h-14 w-full rounded-lg" />
    </div>

    <AdminEmptyState
        v-else-if="incidents.length === 0"
        figure="vault"
        figure-label="No security incidents"
        description="No security incidents match this filter."
        padding-class="py-12 px-4"
    />

    <div
        v-else
        class="grid flex-1 grid-cols-1 lg:grid-cols-[minmax(20rem,26rem)_minmax(0,1fr)] lg:divide-x lg:divide-neutral-200 dark:lg:divide-neutral-800"
    >
        <!-- Left Incident Queue -->
        <ul
            class="min-w-0 divide-y divide-neutral-200/80 dark:divide-neutral-800/80"
            :class="mobileDetailOpen ? 'hidden lg:block' : 'block'"
            aria-label="Security incidents"
        >
            <li
                v-for="item in incidents"
                :key="item.id"
                class="[content-visibility:auto] [contain-intrinsic-size:68px]"
            >
                <button
                    type="button"
                    class="group flex w-full cursor-pointer items-start justify-between gap-3 border-s-2 px-4 py-3.5 text-left transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                    :class="
                        selectedIncident?.id === item.id
                            ? 'border-s-neutral-950 bg-neutral-100/80 dark:border-s-white dark:bg-neutral-900'
                            : 'border-s-transparent hover:bg-neutral-50 dark:hover:bg-neutral-900/50'
                    "
                    @click="handleSelect(item)"
                >
                    <div class="flex min-w-0 flex-1 items-start gap-2.5">
                        <!-- Unified left status icon colored by severity when open -->
                        <UTooltip :text="incidentStatusAriaLabel(item.status, item.severity)">
                            <UIcon
                                :name="incidentStatusIcon(item.status)"
                                class="mt-0.5 size-4 shrink-0"
                                :class="incidentStatusIconClass(item.status, item.severity)"
                                :aria-label="incidentStatusAriaLabel(item.status, item.severity)"
                            />
                        </UTooltip>

                        <div class="min-w-0 flex-1">
                            <p
                                class="truncate text-[14px]/5 font-medium text-neutral-950 dark:text-white"
                            >
                                {{ normalizeIncidentTitle(item) }}
                            </p>
                            <div
                                class="mt-0.5 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                <span>{{ formatSecurityCategory(item.category) }}</span>
                                <template
                                    v-for="(fact, idx) in extractIncidentHighlights(item)"
                                    :key="`${idx}:${fact}`"
                                >
                                    <span aria-hidden="true">·</span>
                                    <span class="truncate text-neutral-700 dark:text-neutral-300">
                                        {{ fact }}
                                    </span>
                                </template>
                            </div>
                        </div>
                    </div>

                    <div class="flex shrink-0 items-center gap-2.5 pt-0.5">
                        <div
                            class="flex flex-col items-end gap-0.5 whitespace-nowrap text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            <span>{{ formatRelativeTime(item.last_seen_at, snapshotNowMs) }}</span>
                            <span class="text-[11px]/4 text-neutral-400 dark:text-neutral-500">
                                {{ item.occurrence_count }}x
                            </span>
                        </div>

                        <UTooltip v-if="item.assignee" :text="`Assigned to ${item.assignee.name}`">
                            <UAvatar
                                :src="item.assignee.image"
                                :alt="item.assignee.name"
                                size="2xs"
                            />
                        </UTooltip>
                    </div>
                </button>
            </li>
        </ul>

        <!-- Right Flush Triage Inspector -->
        <AdminSecurityIncidentInspector
            v-if="selectedIncident"
            :class="mobileDetailOpen ? 'flex' : 'hidden lg:flex'"
            :incident="selectedIncident"
            :assignable-owners="assignableOwners"
            :current-owner-id="currentOwnerId"
            :busy="busyIds.has(selectedIncident.id)"
            :time-zone="timeZone"
            :snapshot-now-ms="snapshotNowMs"
            @back="mobileDetailOpen = false"
            @update="emit('update', $event)"
        />
    </div>
</template>
