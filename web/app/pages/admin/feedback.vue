<script setup lang="ts">
import type { FeedbackLinkedIssue } from "~~/shared/types/source-control";
import type {
    AdminFeedbackIssueCreateResponse,
    AdminFeedbackItem,
    AdminFeedbackListResponse,
    AdminFeedbackUpdateResponse,
    FeedbackFilter,
    FeedbackStatus,
} from "~~/shared/types/voicett";
import { formatNumber } from "~~/shared/utils/format";

import type { FeedbackIssueSubmitPayload } from "~/components/admin/feedback/IssueModal.vue";
import { adminClientCache } from "~/utils/admin-cache";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Feedback - voicett",
});

const FEEDBACK_CACHE_TTL_MS = 15_000;

const selectedFilter = ref<FeedbackFilter>("open");
const errorMessage = ref<string | null>(null);
const bannerNotice = ref<{ text: string; url?: string } | null>(null);
const updatingIds = useBusySet<number>();

const issueModalOpen = ref(false);
const issueTarget = ref<AdminFeedbackItem | null>(null);
const issueSubmitting = ref(false);
const issueModalError = ref<string | null>(null);
let issueModalGeneration = 0;

watch(issueModalOpen, (open) => {
    if (!open) {
        issueModalGeneration++;
    }
});

const { timeZone } = useAdminTimeZone();
const { syncFeedbackOpenCount } = useAdminNavBadges();
const tabElements = new Map<FeedbackFilter, HTMLButtonElement>();

function setTabRef(id: FeedbackFilter, el: unknown): void {
    if (el instanceof HTMLButtonElement) {
        tabElements.set(id, el);
    } else {
        tabElements.delete(id);
    }
}

const reqFetch = useRequestFetch();
const { handleAuthFailure, handleFetchError } = useAdminAuth();
let stateRevision = 0;

const { data: initialFeedback, pending: initialPending } =
    await useAsyncData<AdminFeedbackListResponse | null>(
        "admin-feedback-open",
        () =>
            adminClientCache.isFeedbackFresh("open", FEEDBACK_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getFeedback("open"))
                : adminClientCache
                      .dedup("feedback:open:100", () =>
                          reqFetch<AdminFeedbackListResponse>("/api/admin/feedback", {
                              query: { status: "open", limit: 100 },
                          }),
                      )
                      .catch((err: unknown) => {
                          if (!handleFetchError(err) && import.meta.client) {
                              errorMessage.value = "Failed to load feedback submissions.";
                          }
                          return null;
                      }),
        { lazy: true },
    );

const data = shallowRef<AdminFeedbackListResponse | null>(
    initialFeedback.value ?? adminClientCache.getFeedback("open"),
);

function applyInitialFeedback(next: AdminFeedbackListResponse | null | undefined): void {
    if (!next || stateRevision > 0) {
        return;
    }
    syncFeedbackOpenCount(next.counts.open);
    if (selectedFilter.value === "open") {
        data.value = next;
    }
    seedClientCache(
        next,
        () => adminClientCache.isFeedbackFresh("open", FEEDBACK_CACHE_TTL_MS),
        (v) => adminClientCache.setFeedback("open", v),
    );
}

applyInitialFeedback(initialFeedback.value);
watch(initialFeedback, (next) => {
    applyInitialFeedback(next);
});

const filterTask = useAbortableTask();

function openCreateIssueModal(item: AdminFeedbackItem): void {
    issueModalGeneration++;
    issueTarget.value = item;
    issueSubmitting.value = false;
    issueModalError.value = null;
    issueModalOpen.value = true;
}

function attachLinkedIssue(
    feedbackId: number,
    linkedIssue: FeedbackLinkedIssue,
    feedbackUpdate?: AdminFeedbackUpdateResponse,
): void {
    stateRevision++;
    const currentFilter = selectedFilter.value;
    const currentData = data.value;
    if (!currentData || currentData.status !== currentFilter) {
        adminClientCache.clearFeedbackExcept();
        void loadFeedback(currentFilter, true);
        return;
    }

    let nextItems: AdminFeedbackItem[];
    let nextCounts = currentData.counts;
    let nextTimestamp = currentData.timestamp;

    if (feedbackUpdate) {
        nextCounts = feedbackUpdate.counts;
        nextTimestamp = feedbackUpdate.timestamp;
        const existingItem = currentData.items.find((entry) => entry.id === feedbackId);
        const updatedItem: AdminFeedbackItem = {
            ...feedbackUpdate.item,
            linked_issue: linkedIssue,
            ...(existingItem?.security_risk ? { security_risk: existingItem.security_risk } : {}),
        };
        const matchesCurrentFilter =
            currentFilter === "all" || updatedItem.status === currentFilter;
        nextItems = matchesCurrentFilter
            ? currentData.items.map((entry) => (entry.id === feedbackId ? updatedItem : entry))
            : currentData.items.filter((entry) => entry.id !== feedbackId);
    } else {
        nextItems = currentData.items.map((entry) =>
            entry.id === feedbackId ? { ...entry, linked_issue: linkedIssue } : entry,
        );
    }

    const nextSnapshot: AdminFeedbackListResponse = {
        ...currentData,
        timestamp: nextTimestamp,
        counts: nextCounts,
        items: nextItems,
    };
    data.value = nextSnapshot;
    syncFeedbackOpenCount(nextSnapshot.counts.open);
    adminClientCache.setFeedback(currentFilter, nextSnapshot);
    adminClientCache.clearFeedbackExcept(currentFilter);
}

async function submitCreateIssue(payload: FeedbackIssueSubmitPayload): Promise<void> {
    const target = issueTarget.value;
    if (!target || issueSubmitting.value) {
        return;
    }

    const myGen = issueModalGeneration;
    issueSubmitting.value = true;
    issueModalError.value = null;
    bannerNotice.value = null;

    try {
        const res = await fetch("/api/admin/feedback/issue", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({
                feedback_id: target.id,
                title: payload.title,
                body: payload.body,
                labels: payload.labels,
                resolve_feedback: payload.resolveFeedback,
            }),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (res.status === 409) {
            const conflict = (await res.json().catch(() => null)) as {
                message?: string;
                data?: { linked_issue?: FeedbackLinkedIssue };
                linked_issue?: FeedbackLinkedIssue;
            } | null;
            const existingLink = conflict?.linked_issue ?? conflict?.data?.linked_issue;
            if (existingLink) {
                attachLinkedIssue(target.id, existingLink);
                if (myGen === issueModalGeneration) {
                    issueModalOpen.value = false;
                }
                bannerNotice.value = {
                    text: `Feedback #${target.id} is already linked to issue #${existingLink.issue_number}.`,
                    url: existingLink.issue_url,
                };
                return;
            }
            if (myGen === issueModalGeneration) {
                issueModalError.value =
                    conflict?.message ?? "An issue already exists for this feedback.";
            }
            return;
        }
        if (!res.ok) {
            const errPayload = (await res.json().catch(() => null)) as {
                message?: string;
            } | null;
            if (myGen === issueModalGeneration) {
                issueModalError.value = errPayload?.message ?? "Failed to create GitHub issue.";
            }
            return;
        }

        const created = (await res.json()) as AdminFeedbackIssueCreateResponse;
        attachLinkedIssue(target.id, created.linked_issue, created.feedback_update);
        adminClientCache.clearSourceControl("open");
        if (myGen === issueModalGeneration) {
            issueModalOpen.value = false;
        }
        const warnings = [created.resolve_warning, created.link_save_warning].filter(
            (w): w is string => Boolean(w),
        );
        bannerNotice.value = {
            text:
                warnings.length > 0
                    ? `Created issue #${created.linked_issue.issue_number}. ${warnings.join(" ")}`
                    : `Created GitHub issue #${created.linked_issue.issue_number}.`,
            url: created.linked_issue.issue_url,
        };
    } catch {
        if (myGen === issueModalGeneration) {
            issueModalError.value = "Failed to create GitHub issue. Check your connection.";
        }
    } finally {
        if (myGen === issueModalGeneration) {
            issueSubmitting.value = false;
        }
    }
}

async function loadFeedback(filter: FeedbackFilter, force = false): Promise<void> {
    stateRevision++;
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
            if (handleAuthFailure(res) || !isCurrent()) {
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
            syncFeedbackOpenCount(json.counts.open);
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
    await updatingIds.run(item.id, async () => {
        const nextStatus: FeedbackStatus = item.status === "open" ? "resolved" : "open";
        errorMessage.value = null;

        try {
            const res = await fetch("/api/admin/feedback", {
                method: "PATCH",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ id: item.id, status: nextStatus }),
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = "Failed to update feedback status.";
                return;
            }
            const updated = (await res.json()) as AdminFeedbackUpdateResponse;
            stateRevision++;
            syncFeedbackOpenCount(updated.counts.open);
            const mergedUpdatedItem: AdminFeedbackItem = {
                ...updated.item,
                ...(item.linked_issue ? { linked_issue: item.linked_issue } : {}),
                ...(item.security_risk ? { security_risk: item.security_risk } : {}),
            };
            const currentFilter = selectedFilter.value;
            const currentData = data.value;

            if (currentData && currentData.status === currentFilter) {
                const matchesCurrentFilter =
                    currentFilter === "all" || mergedUpdatedItem.status === currentFilter;
                const hasExisting = currentData.items.some(
                    (entry) => entry.id === mergedUpdatedItem.id,
                );
                let nextItems: AdminFeedbackItem[];
                if (matchesCurrentFilter) {
                    nextItems = hasExisting
                        ? currentData.items.map((entry) =>
                              entry.id === mergedUpdatedItem.id ? mergedUpdatedItem : entry,
                          )
                        : [mergedUpdatedItem, ...currentData.items];
                } else {
                    nextItems = currentData.items.filter(
                        (entry) => entry.id !== mergedUpdatedItem.id,
                    );
                }

                const nextSnapshot: AdminFeedbackListResponse = {
                    ...currentData,
                    timestamp: updated.timestamp,
                    status: currentFilter,
                    counts: updated.counts,
                    items: nextItems,
                };
                data.value = nextSnapshot;
                adminClientCache.setFeedback(currentFilter, nextSnapshot);
                adminClientCache.clearFeedbackExcept(currentFilter);
            } else {
                adminClientCache.clearFeedbackExcept();
                void loadFeedback(currentFilter, true);
            }
        } catch {
            errorMessage.value = "Failed to update feedback status.";
        }
    });
}

onMounted(() => {
    if (
        !initialPending.value &&
        (!data.value ||
            !adminClientCache.isFeedbackFresh(selectedFilter.value, FEEDBACK_CACHE_TTL_MS))
    ) {
        void loadFeedback(selectedFilter.value, false);
    }
});

const counts = computed(() => data.value?.counts ?? { open: 0, resolved: 0, total: 0 });
const items = computed(() => data.value?.items ?? []);
const pending = computed(
    () => (initialPending.value || filterTask.loading.value) && data.value === null,
);
const issueCreationEnabled = computed(() => data.value?.issue_creation_enabled === true);
const issueRepo = computed(() => data.value?.issue_repo ?? "liria24/voicett");

const emptyMessage = computed(() => {
    if (selectedFilter.value === "open") {
        return "No open feedback.";
    }
    if (selectedFilter.value === "resolved") {
        return "No resolved feedback yet.";
    }
    return "No feedback submissions yet. Users can send reports with /feedback in Discord.";
});

const filterTabs = computed<Array<{ id: FeedbackFilter; label: string; count: number | null }>>(
    () => [
        { id: "open", label: "Open", count: data.value ? counts.value.open : null },
        { id: "resolved", label: "Resolved", count: data.value ? counts.value.resolved : null },
        { id: "all", label: "All", count: data.value ? counts.value.total : null },
    ],
);

function onTabKeyDown(event: KeyboardEvent, currentIndex: number): void {
    const tabs = filterTabs.value;
    if (tabs.length === 0) {
        return;
    }
    let nextIndex: number;
    if (event.key === "ArrowRight") {
        nextIndex = (currentIndex + 1) % tabs.length;
    } else if (event.key === "ArrowLeft") {
        nextIndex = (currentIndex - 1 + tabs.length) % tabs.length;
    } else if (event.key === "Home") {
        nextIndex = 0;
    } else if (event.key === "End") {
        nextIndex = tabs.length - 1;
    } else {
        return;
    }
    event.preventDefault();
    const target = tabs[nextIndex];
    if (target) {
        void loadFeedback(target.id);
        tabElements.get(target.id)?.focus();
    }
}
</script>

<template>
    <AdminPanel
        id="feedback"
        title="Feedback"
        :loading="initialPending || filterTask.loading.value"
        :last-updated="data?.timestamp"
        @refresh="loadFeedback(selectedFilter, true)"
    >
        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            :description="errorMessage"
            class="mb-6"
        />

        <UAlert
            v-if="bannerNotice"
            color="success"
            variant="subtle"
            :description="bannerNotice.text"
            class="mb-6"
        >
            <template v-if="bannerNotice.url" #actions>
                <UButton
                    :to="bannerNotice.url"
                    target="_blank"
                    external
                    color="neutral"
                    variant="outline"
                    size="xs"
                    trailing-icon="i-ph-arrow-up-right"
                    label="Open on GitHub"
                />
            </template>
        </UAlert>

        <section
            class="flex min-h-105 flex-col rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div
                class="flex flex-wrap items-center justify-between gap-3 border-b border-neutral-200 px-5 pt-3 dark:border-neutral-800"
            >
                <div
                    role="tablist"
                    aria-label="Filter feedback status"
                    class="-mb-px flex items-center gap-5 overflow-x-auto"
                >
                    <button
                        v-for="(tab, idx) in filterTabs"
                        :id="`fb-tab-${tab.id}`"
                        :key="tab.id"
                        :ref="(el) => setTabRef(tab.id, el)"
                        type="button"
                        role="tab"
                        :aria-selected="selectedFilter === tab.id"
                        :aria-controls="`fb-panel-${tab.id}`"
                        :tabindex="selectedFilter === tab.id ? 0 : -1"
                        class="inline-flex shrink-0 cursor-pointer items-baseline gap-1.5 border-b-2 pb-3 pt-1 text-[14px] font-medium transition-colors duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-900 dark:focus-visible:ring-white"
                        :class="
                            selectedFilter === tab.id
                                ? 'border-neutral-950 text-neutral-950 dark:border-white dark:text-white'
                                : 'border-transparent text-neutral-500 hover:text-neutral-900 dark:text-neutral-400 dark:hover:text-neutral-100'
                        "
                        @click="loadFeedback(tab.id)"
                        @keydown="onTabKeyDown($event, idx)"
                    >
                        <span>{{ tab.label }}</span>
                        <span
                            class="text-[13px] tabular-nums"
                            :class="
                                selectedFilter === tab.id
                                    ? 'text-neutral-600 dark:text-neutral-300'
                                    : 'text-neutral-500 dark:text-neutral-400'
                            "
                        >
                            {{ tab.count !== null ? formatNumber(tab.count) : "-" }}
                        </span>
                    </button>
                </div>

                <span class="pb-2.5 text-[13px] text-neutral-500 dark:text-neutral-400">
                    Received via /feedback
                </span>
            </div>

            <div
                :id="`fb-panel-${selectedFilter}`"
                role="tabpanel"
                :aria-labelledby="`fb-tab-${selectedFilter}`"
                class="flex-1 p-5"
            >
                <AdminFeedbackList
                    :items="items"
                    :pending="pending"
                    :empty-message="emptyMessage"
                    :issue-creation-enabled="issueCreationEnabled"
                    :updating-ids="updatingIds.busy.value"
                    :time-zone="timeZone"
                    @create-issue="openCreateIssueModal($event)"
                    @toggle-status="toggleStatus($event)"
                />
            </div>
        </section>

        <AdminFeedbackIssueModal
            v-model:open="issueModalOpen"
            v-model:error="issueModalError"
            :target="issueTarget"
            :issue-repo="issueRepo"
            :submitting="issueSubmitting"
            @submit="submitCreateIssue($event)"
        />
    </AdminPanel>
</template>
