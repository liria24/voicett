<script setup lang="ts">
import type { Deferred } from "@void/vue";
import { computed, ref } from "vue";
import AdminPanel from "../../components/AdminPanel.vue";
import SegmentedControl, { type SegmentedOption } from "../../components/SegmentedControl.vue";
import StatCard from "../../components/StatCard.vue";
import StatGrid from "../../components/StatGrid.vue";
import { useAbortableTask } from "../../composables/useAbortableTask";
import { useDeferredCached } from "../../composables/useDeferredCached";
import type {
    AdminFeedbackItem,
    AdminFeedbackListResponse,
    AdminFeedbackUpdateResponse,
    FeedbackFilter,
    FeedbackStatus,
} from "../../types/voicett";
import { adminClientCache } from "../../utils/admin-cache";
import {
    formatClockTime,
    formatDateTime,
    formatFeedbackCategory,
    formatNumber,
} from "../../utils/format";

const FEEDBACK_CACHE_TTL_MS = 15_000;

const props = defineProps<{
    initialFeedback: Deferred<AdminFeedbackListResponse | null>;
}>();

const selectedFilter = ref<FeedbackFilter>("open");
const errorMessage = ref<string | null>(null);
const updatingIds = ref<Set<number>>(new Set());

const filterOptions: readonly SegmentedOption<FeedbackFilter>[] = [
    { value: "open", label: "Open" },
    { value: "resolved", label: "Resolved" },
    { value: "all", label: "All" },
];

const { data, pending: initialPending } = useDeferredCached(() => props.initialFeedback, {
    readCache: () => adminClientCache.getFeedback("open"),
    writeCache: (val) => adminClientCache.setFeedback(val.status, val),
    shouldApply: (val) => selectedFilter.value === val.status,
});

const filterTask = useAbortableTask();

async function loadFeedback(filter: FeedbackFilter, force = false): Promise<void> {
    selectedFilter.value = filter;
    errorMessage.value = null;
    const cached = adminClientCache.getFeedback(filter);
    data.value = cached;

    if (!force && cached && adminClientCache.isFeedbackFresh(filter, FEEDBACK_CACHE_TTL_MS)) {
        filterTask.abort();
        return;
    }

    await filterTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch(
                `/api/admin/feedback?status=${filter}&limit=100${force ? "&refresh=1" : ""}`,
                { signal },
            );
            if (!isCurrent()) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = "Failed to load feedback submissions.";
                return;
            }
            const json = (await res.json()) as AdminFeedbackListResponse;
            if (!isCurrent()) {
                return;
            }
            adminClientCache.setFeedback(filter, json);
            if (selectedFilter.value === filter) {
                data.value = json;
            }
        } catch {
            if (isCurrent()) {
                errorMessage.value = "Failed to load feedback submissions.";
            }
        }
    });
}

async function toggleStatus(item: AdminFeedbackItem): Promise<void> {
    if (updatingIds.value.has(item.id)) {
        return;
    }
    const nextStatus: FeedbackStatus = item.status === "open" ? "resolved" : "open";
    const nextSet = new Set(updatingIds.value);
    nextSet.add(item.id);
    updatingIds.value = nextSet;
    errorMessage.value = null;

    try {
        const res = await fetch("/api/admin/feedback", {
            method: "PATCH",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ id: item.id, status: nextStatus }),
        });
        if (!res.ok) {
            errorMessage.value = "Failed to update feedback status.";
            return;
        }
        const updated = (await res.json()) as AdminFeedbackUpdateResponse;
        const currentFilter = selectedFilter.value;
        const currentData = data.value;

        if (currentData && currentData.status === currentFilter) {
            const matchesCurrentFilter =
                currentFilter === "all" || updated.item.status === currentFilter;
            const hasExisting = currentData.items.some((entry) => entry.id === updated.item.id);
            let nextItems: AdminFeedbackItem[];
            if (matchesCurrentFilter) {
                nextItems = hasExisting
                    ? currentData.items.map((entry) =>
                          entry.id === updated.item.id ? updated.item : entry,
                      )
                    : [updated.item, ...currentData.items];
            } else {
                nextItems = currentData.items.filter((entry) => entry.id !== updated.item.id);
            }

            const nextSnapshot: AdminFeedbackListResponse = {
                timestamp: updated.timestamp,
                status: currentFilter,
                counts: updated.counts,
                items: nextItems,
            };
            data.value = nextSnapshot;
            adminClientCache.setFeedback(currentFilter, nextSnapshot);
            adminClientCache.clearFeedbackExcept(currentFilter);
        } else {
            // User switched tabs while PATCH was in flight; invalidate caches and reload active tab.
            adminClientCache.clearFeedbackExcept();
            void loadFeedback(currentFilter, true);
        }
    } catch {
        errorMessage.value = "Failed to update feedback status.";
    } finally {
        const cleaned = new Set(updatingIds.value);
        cleaned.delete(item.id);
        updatingIds.value = cleaned;
    }
}

const counts = computed(() => data.value?.counts ?? { open: 0, resolved: 0, total: 0 });
const items = computed(() => data.value?.items ?? []);
const pending = computed(
    () => (initialPending.value || filterTask.loading.value) && data.value === null,
);

const emptyMessage = computed(() => {
    if (selectedFilter.value === "open") {
        return "No open feedback.";
    }
    if (selectedFilter.value === "resolved") {
        return "No resolved feedback yet.";
    }
    return "No feedback submissions yet. Users can send reports with /feedback in Discord.";
});
</script>

<template>
    <AdminPanel
        id="feedback"
        title="Feedback"
        :loading="filterTask.loading.value || pending"
        :last-updated="formatClockTime(data?.timestamp)"
        @refresh="loadFeedback(selectedFilter, true)"
    >
        <template #controls>
            <SegmentedControl
                :model-value="selectedFilter"
                :options="filterOptions"
                label="Filter feedback status"
                @update:model-value="loadFeedback($event)"
            />
        </template>

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            :description="errorMessage"
            class="mb-6"
        />

        <StatGrid :cols="3">
            <StatCard
                label="Open"
                :value="data ? formatNumber(counts.open) : '-'"
                detail="Awaiting review"
            />
            <StatCard
                label="Resolved"
                :value="data ? formatNumber(counts.resolved) : '-'"
                detail="Handled submissions"
            />
            <StatCard
                label="Total"
                :value="data ? formatNumber(counts.total) : '-'"
                detail="Received via /feedback"
            />
        </StatGrid>

        <section
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Submissions
                </h2>
                <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                    {{ formatNumber(items.length) }}
                </span>
            </div>

            <div
                v-if="pending"
                class="space-y-3"
                aria-hidden="true"
            >
                <USkeleton class="h-20 w-full rounded-lg" />
                <USkeleton class="h-20 w-full rounded-lg" />
            </div>

            <UEmpty
                v-else-if="items.length === 0"
                variant="naked"
                :description="emptyMessage"
                :ui="{ root: 'py-12', description: 'text-[13px] text-neutral-500 dark:text-neutral-400' }"
            />

            <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <li
                    v-for="item in items"
                    :key="item.id"
                    class="flex flex-col justify-between gap-4 py-4 first:pt-1 last:pb-1 sm:flex-row sm:items-start"
                >
                    <div class="min-w-0 flex-1">
                        <div class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px] text-neutral-500 dark:text-neutral-400">
                            <span class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white">
                                <span
                                    class="h-1.5 w-1.5 rounded-full"
                                    :class="
                                        item.status === 'open'
                                            ? 'bg-emerald-500'
                                            : 'bg-neutral-300 dark:bg-neutral-700'
                                    "
                                />
                                <span>{{ formatFeedbackCategory(item.category) }}</span>
                            </span>
                            <span aria-hidden="true">·</span>
                            <span class="truncate text-neutral-700 dark:text-neutral-300" :title="item.guild_id">
                                {{ item.guild_name }}
                            </span>
                            <span aria-hidden="true">·</span>
                            <span class="truncate" :title="item.user_id">
                                {{ item.user_name }}
                            </span>
                            <span aria-hidden="true">·</span>
                            <span class="tabular-nums">
                                {{ formatDateTime(item.created_at) }}
                            </span>
                        </div>

                        <p class="mt-2 max-w-[65ch] whitespace-pre-wrap break-words text-[14px] leading-relaxed text-neutral-900 dark:text-neutral-100">
                            {{ item.message }}
                        </p>

                        <p
                            v-if="item.resolved_at"
                            class="mt-1.5 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            Resolved {{ formatDateTime(item.resolved_at) }}
                        </p>
                    </div>

                    <div class="shrink-0">
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="sm"
                            :icon="
                                item.status === 'open'
                                    ? 'i-ph-check'
                                    : 'i-ph-arrow-counter-clockwise'
                            "
                            :label="item.status === 'open' ? 'Resolve' : 'Reopen'"
                            :loading="updatingIds.has(item.id)"
                            class="bg-white dark:bg-neutral-950"
                            @click="toggleStatus(item)"
                        />
                    </div>
                </li>
            </ul>
        </section>
    </AdminPanel>
</template>
