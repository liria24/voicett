<script setup lang="ts">
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";
import type { FeedbackLinkedIssue } from "~~/shared/types/source-control";
import type {
    AdminFeedbackIssueCreateResponse,
    AdminFeedbackItem,
    AdminFeedbackListResponse,
    AdminFeedbackUpdateResponse,
    FeedbackFilter,
    FeedbackStatus,
} from "~~/shared/types/voicett";
import {
    formatDateTime,
    formatFeedbackCategory,
    formatNumber,
} from "~~/shared/utils/format";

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
const updatingIds = ref<Set<number>>(new Set());

const issueModalOpen = ref(false);
const issueTarget = ref<AdminFeedbackItem | null>(null);
const issueTitle = ref("");
const issueBody = ref("");
const issueLabelsText = ref("");
const issueResolveAfter = ref(false);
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

const data = ref<AdminFeedbackListResponse | null>(
    initialFeedback.value ?? adminClientCache.getFeedback("open"),
);
if (
    import.meta.client &&
    initialFeedback.value &&
    !adminClientCache.isFeedbackFresh("open", FEEDBACK_CACHE_TTL_MS)
) {
    adminClientCache.setFeedback("open", initialFeedback.value);
}
const filterTask = useAbortableTask();

function handleAuthFailure(res: Response): boolean {
    if (res.status === 401 || res.status === 403) {
        window.location.href = "/login";
        return true;
    }
    return false;
}

function buildIssueDefaults(item: AdminFeedbackItem): {
    title: string;
    body: string;
    labels: string;
} {
    const firstLine =
        item.message
            .split(/\r?\n/)
            .map((line) => line.trim())
            .find((line) => line.length > 0) ?? "User feedback";
    const trimmedSummary = firstLine.length > 72 ? `${firstLine.slice(0, 69)}...` : firstLine;
    const prefix =
        item.category === "bug"
            ? "[Bug]"
            : item.category === "feature"
              ? "[Feature]"
              : "[Feedback]";
    const defaultLabels =
        item.category === "bug"
            ? "bug, feedback"
            : item.category === "feature"
              ? "enhancement, feedback"
              : "feedback";

    const body = [
        `### Feedback #${item.id}`,
        "",
        `- **Category**: ${formatFeedbackCategory(item.category)}`,
        `- **Guild**: ${item.guild_name} (\`${item.guild_id}\`)`,
        `- **Submitted by**: ${item.user_name} (\`${item.user_id}\`)`,
        `- **Submitted at**: ${item.created_at}`,
        "",
        "### Message",
        "",
        item.message,
    ].join("\n");

    return {
        title: `${prefix} ${trimmedSummary}`,
        body,
        labels: defaultLabels,
    };
}

function openCreateIssueModal(item: AdminFeedbackItem): void {
    const defaults = buildIssueDefaults(item);
    issueModalGeneration++;
    issueTarget.value = item;
    issueTitle.value = defaults.title;
    issueBody.value = defaults.body;
    issueLabelsText.value = defaults.labels;
    issueResolveAfter.value = false;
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

async function submitCreateIssue(): Promise<void> {
    const target = issueTarget.value;
    if (!target || issueSubmitting.value) {
        return;
    }
    const title = issueTitle.value.trim();
    if (!title) {
        issueModalError.value = "Title is required.";
        return;
    }

    const labels = issueLabelsText.value
        .split(",")
        .map((label) => label.trim())
        .filter((label) => label.length > 0);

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
                title,
                body: issueBody.value,
                labels,
                resolve_feedback: issueResolveAfter.value,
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
        bannerNotice.value = {
            text: created.resolve_warning
                ? `Created issue #${created.linked_issue.issue_number}. ${created.resolve_warning}`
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
            const hasExisting = currentData.items.some((entry) => entry.id === mergedUpdatedItem.id);
            let nextItems: AdminFeedbackItem[];
            if (matchesCurrentFilter) {
                nextItems = hasExisting
                    ? currentData.items.map((entry) =>
                          entry.id === mergedUpdatedItem.id ? mergedUpdatedItem : entry,
                      )
                    : [mergedUpdatedItem, ...currentData.items];
            } else {
                nextItems = currentData.items.filter((entry) => entry.id !== mergedUpdatedItem.id);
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

onMounted(() => {
    if (!data.value || !adminClientCache.isFeedbackFresh(selectedFilter.value, FEEDBACK_CACHE_TTL_MS)) {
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

            <div v-if="pending" class="space-y-3" aria-hidden="true">
                <USkeleton class="h-20 w-full rounded-lg" />
                <USkeleton class="h-20 w-full rounded-lg" />
            </div>

            <UEmpty
                v-else-if="items.length === 0"
                variant="naked"
                :description="emptyMessage"
                :ui="{
                    root: 'py-12',
                    description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                }"
            />

            <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <li
                    v-for="item in items"
                    :key="item.id"
                    class="flex flex-col justify-between gap-4 py-4 first:pt-1 last:pb-1 sm:flex-row sm:items-start"
                >
                    <div class="min-w-0 flex-1">
                        <div
                            class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px] text-neutral-500 dark:text-neutral-400"
                        >
                            <span
                                class="inline-flex items-center gap-1.5 font-medium text-neutral-950 dark:text-white"
                            >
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
                            <span
                                class="truncate text-neutral-700 dark:text-neutral-300"
                                :title="item.guild_id"
                            >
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

                        <p
                            class="mt-2 max-w-[65ch] whitespace-pre-wrap break-words text-[14px] leading-relaxed text-neutral-900 dark:text-neutral-100"
                        >
                            {{ item.message }}
                        </p>

                        <div
                            v-if="
                                item.security_risk &&
                                (item.security_risk.risk_level === 'medium' ||
                                    item.security_risk.risk_level === 'high')
                            "
                            class="mt-2 flex flex-wrap items-center gap-2 rounded-lg border border-amber-200 bg-amber-50 px-2.5 py-1.5 text-[12px] text-amber-900 dark:border-amber-900/60 dark:bg-amber-950/40 dark:text-amber-200"
                        >
                            <UIcon name="i-ph-shield-warning" class="size-3.5 shrink-0" />
                            <span class="font-medium">
                                Prompt injection risk ({{ item.security_risk.risk_level }})
                            </span>
                            <span class="text-amber-700 dark:text-amber-300">
                                {{ item.security_risk.signals.join(", ") }}
                            </span>
                        </div>

                        <p
                            v-if="item.resolved_at"
                            class="mt-1.5 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            Resolved {{ formatDateTime(item.resolved_at) }}
                        </p>
                    </div>

                    <div class="flex shrink-0 flex-wrap items-center gap-2">
                        <UButton
                            v-if="item.linked_issue"
                            :to="item.linked_issue.issue_url"
                            target="_blank"
                            external
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-github-logo"
                            trailing-icon="i-ph-arrow-up-right"
                            :label="`Issue #${item.linked_issue.issue_number}`"
                            class="bg-white dark:bg-neutral-950"
                        />
                        <UTooltip
                            v-else
                            :disabled="issueCreationEnabled"
                            text="Configure GitHub App credentials (non read-only) to create issues"
                        >
                            <UButton
                                color="neutral"
                                variant="outline"
                                size="sm"
                                icon="i-ph-git-branch"
                                label="Create issue"
                                :disabled="!issueCreationEnabled"
                                class="bg-white dark:bg-neutral-950"
                                @click="openCreateIssueModal(item)"
                            />
                        </UTooltip>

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

        <UModal
            v-model:open="issueModalOpen"
            :dismissible="!issueSubmitting"
            :close="{ disabled: issueSubmitting }"
            title="Create GitHub issue"
            :description="`Create an issue in ${issueRepo} linked to feedback #${issueTarget?.id ?? ''}.`"
        >
            <template #body>
                <div class="space-y-4">
                    <UAlert
                        v-if="issueModalError"
                        color="error"
                        variant="subtle"
                        :description="issueModalError"
                    />

                    <div>
                        <label
                            for="feedback-issue-title"
                            class="mb-1.5 block text-[13px] font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Title
                        </label>
                        <UInput
                            id="feedback-issue-title"
                            v-model="issueTitle"
                            placeholder="Issue title"
                            class="w-full"
                            :disabled="issueSubmitting"
                        />
                    </div>

                    <div>
                        <label
                            for="feedback-issue-labels"
                            class="mb-1.5 block text-[13px] font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Labels (comma-separated)
                        </label>
                        <UInput
                            id="feedback-issue-labels"
                            v-model="issueLabelsText"
                            placeholder="bug, feedback"
                            class="w-full"
                            :disabled="issueSubmitting"
                        />
                    </div>

                    <div>
                        <label
                            for="feedback-issue-body"
                            class="mb-1.5 block text-[13px] font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Body (Markdown)
                        </label>
                        <UTextarea
                            id="feedback-issue-body"
                            v-model="issueBody"
                            :rows="8"
                            class="w-full font-mono text-[13px]"
                            :disabled="issueSubmitting"
                        />
                    </div>

                    <UCheckbox
                        v-if="issueTarget?.status === 'open'"
                        v-model="issueResolveAfter"
                        label="Mark feedback as resolved after creating issue"
                        :disabled="issueSubmitting"
                    />
                </div>
            </template>

            <template #footer>
                <div class="flex w-full justify-end gap-2">
                    <UButton
                        color="neutral"
                        variant="outline"
                        label="Cancel"
                        :disabled="issueSubmitting"
                        @click="issueModalOpen = false"
                    />
                    <UButton
                        color="neutral"
                        variant="solid"
                        icon="i-ph-git-branch"
                        label="Create issue"
                        :loading="issueSubmitting"
                        @click="submitCreateIssue"
                    />
                </div>
            </template>
        </UModal>
    </AdminPanel>
</template>
