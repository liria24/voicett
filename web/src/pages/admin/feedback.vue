<script setup lang="ts">
import type { Deferred } from "@void/vue";
import { computed, onBeforeUnmount, ref, watch } from "vue";
import AdminShell from "../../components/AdminShell.vue";
import StatCard from "../../components/StatCard.vue";
import type { OwnerProfile } from "../../types/dashboard";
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

const props = defineProps<{
    owner: OwnerProfile;
    initialFeedback: Deferred<AdminFeedbackListResponse | null>;
}>();

const selectedFilter = ref<FeedbackFilter>("open");
const data = ref<AdminFeedbackListResponse | null>(
    props.initialFeedback.value ?? adminClientCache.feedbackByFilter.open ?? null,
);
const loading = ref(false);
const errorMessage = ref<string | null>(null);
const updatingIds = ref<Set<number>>(new Set());

const filters: Array<{ value: FeedbackFilter; label: string }> = [
    { value: "open", label: "Open" },
    { value: "resolved", label: "Resolved" },
    { value: "all", label: "All" },
];

watch(
    () => props.initialFeedback.value,
    (val) => {
        if (val) {
            adminClientCache.feedbackByFilter[val.status] = val;
            if (selectedFilter.value === val.status) {
                data.value = val;
            }
        }
    },
    { immediate: true },
);

let filterController: AbortController | null = null;
let filterSeq = 0;

onBeforeUnmount(() => {
    filterController?.abort();
});

async function loadFeedback(filter: FeedbackFilter): Promise<void> {
    selectedFilter.value = filter;
    errorMessage.value = null;
    data.value = adminClientCache.feedbackByFilter[filter] ?? null;

    filterController?.abort();
    const controller = new AbortController();
    filterController = controller;
    const seq = ++filterSeq;
    loading.value = true;
    try {
        const res = await fetch(`/api/admin/feedback?status=${filter}&limit=100`, {
            signal: controller.signal,
        });
        if (controller.signal.aborted || seq !== filterSeq) {
            return;
        }
        if (!res.ok) {
            errorMessage.value = "Failed to load feedback submissions.";
            return;
        }
        const json = (await res.json()) as AdminFeedbackListResponse;
        if (controller.signal.aborted || seq !== filterSeq) {
            return;
        }
        adminClientCache.feedbackByFilter[filter] = json;
        if (selectedFilter.value === filter) {
            data.value = json;
        }
    } catch {
        if (!controller.signal.aborted && seq === filterSeq) {
            errorMessage.value = "Failed to load feedback submissions.";
        }
    } finally {
        if (seq === filterSeq) {
            loading.value = false;
        }
    }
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
        if (data.value) {
            const currentFilter = selectedFilter.value;
            const nextItems =
                currentFilter === "all"
                    ? data.value.items.map((entry) =>
                          entry.id === updated.item.id ? updated.item : entry,
                      )
                    : data.value.items.filter((entry) => entry.id !== updated.item.id);
            const nextSnapshot: AdminFeedbackListResponse = {
                timestamp: updated.timestamp,
                status: currentFilter,
                counts: updated.counts,
                items: nextItems,
            };
            data.value = nextSnapshot;
            adminClientCache.feedbackByFilter[currentFilter] = nextSnapshot;
            // Invalidate other filter caches so switching tabs reflects the change immediately.
            for (const f of ["open", "resolved", "all"] as FeedbackFilter[]) {
                if (f !== currentFilter) {
                    delete adminClientCache.feedbackByFilter[f];
                }
            }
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
const pending = computed(() => props.initialFeedback.loading && data.value === null);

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
    <AdminShell
        :owner="props.owner"
        active-path="/admin/feedback"
        title="Feedback"
        :loading="loading || pending"
        :last-updated="formatClockTime(data?.timestamp)"
        @refresh="loadFeedback(selectedFilter)"
    >
        <template #controls>
            <div
                role="group"
                aria-label="Filter feedback status"
                class="inline-flex h-8 items-center rounded-lg border border-neutral-200 bg-white p-0.5 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <button
                    v-for="f in filters"
                    :key="f.value"
                    type="button"
                    class="h-full rounded-md px-2.5 text-[13px] font-medium transition-colors duration-150"
                    :class="
                        selectedFilter === f.value
                            ? 'bg-neutral-950 text-white dark:bg-white dark:text-neutral-950'
                            : 'text-neutral-500 hover:text-neutral-950 dark:text-neutral-400 dark:hover:text-white'
                    "
                    @click="loadFeedback(f.value)"
                >
                    {{ f.label }}
                </button>
            </div>
        </template>

        <div
            v-if="errorMessage"
            role="alert"
            class="mb-6 rounded-xl border border-rose-200 bg-rose-50 px-4 py-3 text-[13px] text-rose-700 dark:border-rose-900/70 dark:bg-rose-950/50 dark:text-rose-300"
        >
            {{ errorMessage }}
        </div>

        <div
            class="grid grid-cols-1 gap-px overflow-hidden rounded-xl border border-neutral-200 bg-neutral-200 sm:grid-cols-3 dark:border-neutral-800 dark:bg-neutral-800"
        >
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
        </div>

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
                <div class="h-20 animate-pulse rounded-lg bg-neutral-100 dark:bg-neutral-900" />
                <div class="h-20 animate-pulse rounded-lg bg-neutral-100 dark:bg-neutral-900" />
            </div>

            <div
                v-else-if="items.length === 0"
                class="py-12 text-center text-[13px] text-neutral-500 dark:text-neutral-400"
            >
                {{ emptyMessage }}
            </div>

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
                        <button
                            type="button"
                            :disabled="updatingIds.has(item.id)"
                            class="inline-flex h-8 items-center gap-1.5 rounded-lg border border-neutral-200 bg-white px-2.5 text-[13px] font-medium text-neutral-700 transition-colors duration-150 hover:border-neutral-300 hover:text-neutral-950 disabled:opacity-40 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-300 dark:hover:border-neutral-700 dark:hover:text-white"
                            @click="toggleStatus(item)"
                        >
                            <UIcon
                                :name="
                                    item.status === 'open'
                                        ? 'i-ph-check'
                                        : 'i-ph-arrow-counter-clockwise'
                                "
                                class="h-3.5 w-3.5"
                            />
                            <span>{{ item.status === "open" ? "Resolve" : "Reopen" }}</span>
                        </button>
                    </div>
                </li>
            </ul>
        </section>
    </AdminShell>
</template>
