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
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";

definePageMeta({
    layout: "admin",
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

const filterOptions: readonly SegmentedOption<FeedbackFilter>[] = [
    { value: "open", label: "Open" },
    { value: "resolved", label: "Resolved" },
    { value: "all", label: "All" },
];

const reqFetch = useRequestFetch();
const { handleAuthFailure } = useAdminAuth();

const { data: initialFeedback } = await useAsyncData<AdminFeedbackListResponse | null>(
    "admin-feedback-open",
    () =>
        adminClientCache.isFeedbackFresh("open", FEEDBACK_CACHE_TTL_MS)
            ? Promise.resolve(adminClientCache.getFeedback("open"))
            : adminClientCache.dedup("feedback:open:100", () =>
                  reqFetch<AdminFeedbackListResponse>("/api/admin/feedback", {
                      query: { status: "open", limit: 100 },
                  }).catch(() => null),
              ),
);

const data = shallowRef<AdminFeedbackListResponse | null>(
    initialFeedback.value ?? adminClientCache.getFeedback("open"),
);
seedClientCache(
    initialFeedback.value,
    () => adminClientCache.isFeedbackFresh("open", FEEDBACK_CACHE_TTL_MS),
    (v) => adminClientCache.setFeedback("open", v),
);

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
        !data.value ||
        !adminClientCache.isFeedbackFresh(selectedFilter.value, FEEDBACK_CACHE_TTL_MS)
    ) {
        void loadFeedback(selectedFilter.value, false);
    }
});

const counts = computed(() => data.value?.counts ?? { open: 0, resolved: 0, total: 0 });
const items = computed(() => data.value?.items ?? []);
const pending = computed(() => filterTask.loading.value && data.value === null);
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
</script>

<template>
    <AdminPanel
        id="feedback"
        title="Feedback"
        :loading="filterTask.loading.value"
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

        <AdminFeedbackList
            :items="items"
            :pending="pending"
            :empty-message="emptyMessage"
            :issue-creation-enabled="issueCreationEnabled"
            :updating-ids="updatingIds.busy.value"
            @create-issue="openCreateIssueModal($event)"
            @toggle-status="toggleStatus($event)"
        />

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
