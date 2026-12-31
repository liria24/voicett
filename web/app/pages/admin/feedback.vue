<script setup lang="ts">
import type { FeedbackLinkedIssue } from "~~/shared/types/source-control";
import type {
    AdminFeedbackDeleteResponse,
    AdminFeedbackIssueCreateResponse,
    AdminFeedbackItem,
    AdminFeedbackListResponse,
    AdminFeedbackUpdateResponse,
    FeedbackCategory,
    FeedbackFilter,
    FeedbackStatus,
} from "~~/shared/types/voicett";
import { formatFeedbackCategory, formatNumber } from "~~/shared/utils/format";

import type { FeedbackIssueSubmitPayload } from "~/components/admin/feedback/IssueModal.vue";
import { adminClientCache } from "~/utils/admin-cache";
import {
    ADMIN_CACHE_TTLS,
    ADMIN_DEDUP_KEYS,
    readAdminResponseError,
} from "~/utils/admin-resources";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Feedback - voicett",
});

type CategoryFilter = "all" | FeedbackCategory;

const CATEGORY_FILTER_OPTIONS: Array<{ label: string; value: CategoryFilter }> = [
    { label: "All categories", value: "all" },
    { label: formatFeedbackCategory("bug"), value: "bug" },
    { label: formatFeedbackCategory("feature"), value: "feature" },
    { label: formatFeedbackCategory("other"), value: "other" },
];

const selectedFilter = ref<FeedbackFilter>("open");
const categoryFilter = ref<CategoryFilter>("all");
const searchQuery = ref("");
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

const reqFetch = useRequestFetch();
const { handleAuthFailure, handleFetchError } = useAdminAuth();
let stateRevision = 0;

const { data: initialFeedback, pending: initialPending } =
    await useAsyncData<AdminFeedbackListResponse | null>(
        "admin-feedback-open",
        () =>
            adminClientCache.isFeedbackFresh("open", ADMIN_CACHE_TTLS.feedback)
                ? Promise.resolve(adminClientCache.getFeedback("open"))
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.feedback("open"), () =>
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
        () => adminClientCache.isFeedbackFresh("open", ADMIN_CACHE_TTLS.feedback),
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
            const msg = await readAdminResponseError(res, "Failed to create GitHub issue.");
            if (myGen === issueModalGeneration) {
                issueModalError.value = msg;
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

    if (!force && cached && adminClientCache.isFeedbackFresh(filter, ADMIN_CACHE_TTLS.feedback)) {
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

const deleteModalOpen = ref(false);
const deleteTarget = ref<AdminFeedbackItem | null>(null);
const deleteSubmitting = ref(false);
const deleteModalError = ref<string | null>(null);
let deleteModalGeneration = 0;

watch(deleteModalOpen, (open) => {
    if (!open) {
        deleteModalGeneration++;
    }
});

function openDeleteModal(item: AdminFeedbackItem): void {
    deleteModalGeneration++;
    deleteTarget.value = item;
    deleteSubmitting.value = false;
    deleteModalError.value = null;
    deleteModalOpen.value = true;
}

async function confirmDeleteFeedback(): Promise<void> {
    const target = deleteTarget.value;
    if (!target || deleteSubmitting.value) {
        return;
    }

    const myGen = deleteModalGeneration;
    deleteSubmitting.value = true;
    deleteModalError.value = null;
    bannerNotice.value = null;

    try {
        const res = await fetch(`/api/admin/feedback/${target.id}`, {
            method: "DELETE",
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            const msg = await readAdminResponseError(res, "Failed to delete feedback item.");
            if (myGen === deleteModalGeneration) {
                deleteModalError.value = msg;
            }
            return;
        }
        const deleted = (await res.json()) as AdminFeedbackDeleteResponse;
        stateRevision++;
        syncFeedbackOpenCount(deleted.counts.open);
        const currentFilter = selectedFilter.value;
        const currentData = data.value;
        if (currentData && currentData.status === currentFilter) {
            const nextSnapshot: AdminFeedbackListResponse = {
                ...currentData,
                timestamp: deleted.timestamp,
                counts: deleted.counts,
                items: currentData.items.filter((entry) => entry.id !== target.id),
            };
            data.value = nextSnapshot;
            adminClientCache.setFeedback(currentFilter, nextSnapshot);
            adminClientCache.clearFeedbackExcept(currentFilter);
        } else {
            adminClientCache.clearFeedbackExcept();
            void loadFeedback(currentFilter, true);
        }
        if (myGen === deleteModalGeneration) {
            deleteModalOpen.value = false;
        }
        bannerNotice.value = {
            text: `Permanently deleted feedback #${target.id}.`,
        };
    } catch {
        if (myGen === deleteModalGeneration) {
            deleteModalError.value = "Failed to delete feedback item. Check your connection.";
        }
    } finally {
        if (myGen === deleteModalGeneration) {
            deleteSubmitting.value = false;
        }
    }
}

const {
    open: banModalOpen,
    targetType: banTargetType,
    subjectKey: banSubjectKey,
    scope: banScope,
    submitting: banSubmitting,
    error: banError,
    openBanModal,
    submitBan,
} = useAdminBanAction({
    onCreated(res) {
        const suffix =
            res.disconnected_sessions > 0
                ? ` Disconnected ${res.disconnected_sessions} active session(s).`
                : "";
        bannerNotice.value = {
            text: `Banned ${res.item.subject_key} (${res.item.scope}).${suffix}`,
        };
        adminClientCache.clearFeedbackExcept();
        void loadFeedback(selectedFilter.value, true);
    },
});

onMounted(() => {
    if (
        !initialPending.value &&
        (!data.value ||
            !adminClientCache.isFeedbackFresh(selectedFilter.value, ADMIN_CACHE_TTLS.feedback))
    ) {
        void loadFeedback(selectedFilter.value, false);
    }
});

const counts = computed(() => data.value?.counts ?? { open: 0, resolved: 0, total: 0 });
const rawItems = computed(() => data.value?.items ?? []);

const filteredItems = computed(() => {
    const q = searchQuery.value.trim().toLowerCase();
    const cat = categoryFilter.value;
    return rawItems.value.filter((item) => {
        if (cat !== "all" && item.category !== cat) {
            return false;
        }
        if (!q) {
            return true;
        }
        return (
            item.message.toLowerCase().includes(q) ||
            item.guild_key.toLowerCase().includes(q) ||
            item.user_key.toLowerCase().includes(q) ||
            String(item.id) === q ||
            `#${item.id}` === q
        );
    });
});

const hasActiveLocalFilter = computed(
    () => categoryFilter.value !== "all" || searchQuery.value.trim().length > 0,
);

const pending = computed(
    () => (initialPending.value || filterTask.loading.value) && data.value === null,
);
const issueCreationEnabled = computed(() => data.value?.issue_creation_enabled === true);
const issueRepo = computed(() => data.value?.issue_repo ?? "liria24/voicett");

const emptyMessage = computed(() => {
    if (hasActiveLocalFilter.value) {
        return "No feedback matches the current filter.";
    }
    if (selectedFilter.value === "open") {
        return "No open feedback.";
    }
    if (selectedFilter.value === "resolved") {
        return "No resolved feedback yet.";
    }
    return "No feedback submissions yet. Users can send reports with /feedback in Discord.";
});

const route = useRoute();
const router = useRouter();

function parseSelectedFeedbackId(raw: unknown): number | null {
    const val = Array.isArray(raw) ? raw[0] : raw;
    if (typeof val !== "string" || !/^[1-9]\d*$/.test(val)) {
        return null;
    }
    const n = Number(val);
    return Number.isSafeInteger(n) && n > 0 ? n : null;
}

const requestedSelectedId = computed(() => parseSelectedFeedbackId(route.query.selected));
const expandedForSelectedId = ref<number | null>(null);

function handleSelectFeedback(id: number): void {
    if (requestedSelectedId.value !== id) {
        void router.replace({ query: { ...route.query, selected: String(id) } });
    }
}

watch(
    [requestedSelectedId, rawItems, data],
    ([targetId, list, snap]) => {
        if (targetId === null || !snap || !import.meta.client) {
            return;
        }
        if (list.some((item) => item.id === targetId)) {
            return;
        }
        if (selectedFilter.value !== "all" && expandedForSelectedId.value !== targetId) {
            expandedForSelectedId.value = targetId;
            void loadFeedback("all", false);
        }
    },
    { immediate: true },
);

const snapshotNowMs = computed<number | undefined>(() => {
    const raw = data.value?.timestamp;
    if (!raw) {
        return undefined;
    }
    const parsed = Date.parse(raw);
    return Number.isFinite(parsed) ? parsed : undefined;
});

const filterTabs = computed<Array<{ id: FeedbackFilter; label: string; count: string }>>(() => [
    { id: "open", label: "Open", count: data.value ? formatNumber(counts.value.open) : "-" },
    {
        id: "resolved",
        label: "Resolved",
        count: data.value ? formatNumber(counts.value.resolved) : "-",
    },
    { id: "all", label: "All", count: data.value ? formatNumber(counts.value.total) : "-" },
]);
</script>

<template>
    <AdminPanel
        id="feedback"
        title="Feedback"
        :loading="initialPending || filterTask.loading.value"
        :last-updated="data?.timestamp"
        :flush="true"
        @refresh="loadFeedback(selectedFilter, true)"
    >
        <AdminFlushBanner v-if="errorMessage" tone="error" :description="errorMessage" />

        <AdminFlushBanner v-if="bannerNotice" tone="success" :description="bannerNotice.text">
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
        </AdminFlushBanner>

        <AdminTabbedCard
            :model-value="selectedFilter"
            :tabs="filterTabs"
            label="Filter feedback status"
            id-prefix="fb"
            :flush="true"
            body-class="p-0"
            min-height-class="min-h-0"
            @update:model-value="loadFeedback($event)"
        >
            <template #controls>
                <USelect
                    v-model="categoryFilter"
                    :items="CATEGORY_FILTER_OPTIONS"
                    value-key="value"
                    label-key="label"
                    color="neutral"
                    variant="outline"
                    size="sm"
                    aria-label="Filter feedback category"
                    class="w-36"
                />
                <UInput
                    v-model="searchQuery"
                    icon="i-ph-magnifying-glass"
                    placeholder="Search message or key..."
                    aria-label="Search feedback by message or pseudonymous key"
                    size="sm"
                    class="w-44 sm:w-52"
                />
            </template>

            <AdminFeedbackList
                :items="filteredItems"
                :selected-id="requestedSelectedId"
                :pending="pending"
                :empty-message="emptyMessage"
                :issue-creation-enabled="issueCreationEnabled"
                :updating-ids="updatingIds.busy.value"
                :time-zone="timeZone"
                :snapshot-now-ms="snapshotNowMs"
                @select="handleSelectFeedback($event)"
                @create-issue="openCreateIssueModal($event)"
                @toggle-status="toggleStatus($event)"
                @ban-user="
                    openBanModal({
                        targetType: 'discord_user',
                        subjectKey: $event.user_key,
                        scope: 'feedback',
                    })
                "
                @ban-guild="
                    openBanModal({
                        targetType: 'discord_guild',
                        subjectKey: $event.guild_key,
                        scope: 'feedback',
                    })
                "
                @delete-item="openDeleteModal($event)"
            />
        </AdminTabbedCard>

        <AdminFeedbackIssueModal
            v-model:open="issueModalOpen"
            v-model:error="issueModalError"
            :target="issueTarget"
            :issue-repo="issueRepo"
            :submitting="issueSubmitting"
            @submit="submitCreateIssue($event)"
        />

        <AdminSecurityBanModal
            v-model:open="banModalOpen"
            v-model:error="banError"
            :preset-target-type="banTargetType"
            :preset-subject-key="banSubjectKey"
            :preset-scope="banScope"
            :submitting="banSubmitting"
            @submit="submitBan($event)"
        />

        <UModal
            v-model:open="deleteModalOpen"
            :dismissible="!deleteSubmitting"
            :close="{ disabled: deleteSubmitting }"
            title="Delete feedback permanently"
            description="This permanently deletes the submission from the database and removes any linked issue record."
        >
            <template #body>
                <div class="space-y-3">
                    <UAlert
                        v-if="deleteModalError"
                        color="error"
                        variant="subtle"
                        icon="i-ph-warning-circle"
                        :description="deleteModalError"
                    />
                    <p
                        v-if="deleteTarget"
                        class="text-[13px]/5 text-neutral-700 dark:text-neutral-300"
                    >
                        Delete feedback
                        <span class="font-id font-medium text-neutral-950 dark:text-white">
                            #{{ deleteTarget.id }}
                        </span>
                        from
                        <span class="font-id text-neutral-950 dark:text-white">
                            {{ deleteTarget.user_key }}
                        </span>
                        ? This action cannot be undone.
                    </p>
                </div>
            </template>

            <template #footer>
                <div class="flex w-full justify-end gap-2">
                    <UButton
                        color="neutral"
                        variant="ghost"
                        size="sm"
                        label="Cancel"
                        :disabled="deleteSubmitting"
                        @click="deleteModalOpen = false"
                    />
                    <UButton
                        color="error"
                        variant="solid"
                        size="sm"
                        icon="i-ph-trash"
                        label="Delete permanently"
                        :loading="deleteSubmitting"
                        @click="confirmDeleteFeedback"
                    />
                </div>
            </template>
        </UModal>
    </AdminPanel>
</template>
