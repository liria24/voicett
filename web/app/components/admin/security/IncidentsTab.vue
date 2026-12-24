<script setup lang="ts">
import type { SecurityIncidentItem } from "~~/shared/types/security";
import { formatRelativeTime } from "~~/shared/utils/format";

import {
    extractIncidentHighlights,
    formatIncidentStatus,
    formatSecurityCategory,
    normalizeIncidentTitle,
    securitySeverityDotClass,
} from "~/utils/security-styles";

defineProps<{
    incidents: SecurityIncidentItem[];
    selectedId: number | null;
    pending: boolean;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    select: [item: SecurityIncidentItem];
}>();
</script>

<template>
    <div v-if="pending" class="space-y-3" aria-hidden="true">
        <USkeleton class="h-14 w-full rounded-lg" />
        <USkeleton class="h-14 w-full rounded-lg" />
        <USkeleton class="h-14 w-full rounded-lg" />
    </div>

    <AdminEmptyState
        v-else-if="incidents.length === 0"
        figure="vault"
        figure-label="No security incidents"
        description="No security incidents match this filter."
        padding-class="py-12"
    />

    <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
        <li
            v-for="item in incidents"
            :key="item.id"
            class="py-1 first:pt-0 last:pb-0 [content-visibility:auto] [contain-intrinsic-size:64px]"
        >
            <button
                type="button"
                class="group flex w-full cursor-pointer items-center justify-between gap-4 rounded-lg px-2.5 py-2.5 text-left transition-colors duration-150 hover:bg-neutral-100/80 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-900 dark:hover:bg-neutral-900/80 dark:focus-visible:ring-white"
                :class="
                    selectedId === item.id ? 'bg-neutral-100/90 dark:bg-neutral-900/90' : undefined
                "
                @click="emit('select', item)"
            >
                <div class="flex min-w-0 flex-1 items-start gap-2.5">
                    <span
                        class="mt-1.5 h-2 w-2 shrink-0 rounded-full"
                        :class="securitySeverityDotClass(item.severity)"
                        aria-hidden="true"
                    />
                    <div class="min-w-0 flex-1">
                        <p
                            class="truncate text-[14px] font-medium text-neutral-950 dark:text-white"
                        >
                            {{ normalizeIncidentTitle(item) }}
                        </p>
                        <div
                            class="mt-0.5 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[13px] text-neutral-500 dark:text-neutral-400"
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
                            <span class="sm:hidden" aria-hidden="true">·</span>
                            <span class="tabular-nums sm:hidden">
                                {{ formatIncidentStatus(item.status) }} ·
                                {{ item.occurrence_count }}x ·
                                {{ formatRelativeTime(item.last_seen_at, snapshotNowMs) }}
                            </span>
                        </div>
                    </div>
                </div>

                <div
                    class="hidden shrink-0 items-center gap-3 text-[13px] tabular-nums text-neutral-500 sm:flex dark:text-neutral-400"
                >
                    <span>{{ formatIncidentStatus(item.status) }}</span>
                    <span>{{ item.occurrence_count }}x</span>
                    <span class="min-w-16 text-right">
                        {{ formatRelativeTime(item.last_seen_at, snapshotNowMs) }}
                    </span>
                    <UIcon
                        name="i-ph-caret-right"
                        class="size-3.5 text-neutral-400 transition-transform duration-150 group-hover:translate-x-0.5 dark:text-neutral-600"
                        aria-hidden="true"
                    />
                </div>
            </button>
        </li>
    </ul>
</template>
