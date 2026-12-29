<script setup lang="ts">
import type {
    AdminChangelogDeleteResponse,
    AdminChangelogGenerateResponse,
    AdminChangelogItem,
    AdminChangelogListResponse,
    AdminChangelogMutationResponse,
    AdminChangelogResyncResponse,
    AdminChangelogRunsResponse,
    ChangelogCategory,
    ChangelogFilter,
    ChangelogStatus,
    ChangelogWorkflowRun,
} from "~~/shared/types/voicett";
import {
    extractChangelogLeadParagraph,
    normalizeChangelogVersion,
    suggestNextPrideVersions,
} from "~~/shared/utils/changelog-text";
import { formatDateTime, formatNumber } from "~~/shared/utils/format";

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
    title: "Changelog - voicett",
});

interface ChangelogNotice {
    text: string;
    url?: string;
    urlLabel?: string;
    tone?: "success" | "warning";
}

const selectedFilter = ref<ChangelogFilter>("all");
const errorMessage = ref<string | null>(null);
const flashNotice = useState<ChangelogNotice | null>("admin-changelog-notice", () => null);
const bannerNotice = ref<ChangelogNotice | null>(flashNotice.value);
if (flashNotice.value) {
    flashNotice.value = null;
}

const updatingIds = useBusySet<number>();
const resyncingIds = useBusySet<number>();
const confirmDeleteId = ref<number | null>(null);

// AI Draft generation modal + recent workflow runs (client-side only to keep SSR fast)
const generateModalOpen = ref(false);
const generateVersion = ref("v1.0.0");
const generateFromRef = ref("");
const generateNotes = ref("");
const generating = ref(false);
const generateError = ref<string | null>(null);

const runsData = shallowRef<AdminChangelogRunsResponse | null>(null);
const runsTask = useAbortableTask();

const { timeZone } = useAdminTimeZone();
const reqFetch = useRequestFetch();
const { handleAuthFailure, handleFetchError } = useAdminAuth();
let stateRevision = 0;

const { data: initialChangelog, pending: initialPending } =
    await useAsyncData<AdminChangelogListResponse | null>(
        "admin-changelog-all",
        () =>
            adminClientCache.isChangelogFresh("all", ADMIN_CACHE_TTLS.changelog)
                ? Promise.resolve(adminClientCache.getChangelog("all"))
                : adminClientCache
                      .dedup(ADMIN_DEDUP_KEYS.changelog("all"), () =>
                          reqFetch<AdminChangelogListResponse>("/api/admin/changelog", {
                              query: { status: "all", limit: 100 },
                          }),
                      )
                      .catch((err: unknown) => {
                          if (!handleFetchError(err) && import.meta.client) {
                              errorMessage.value = "Failed to load changelog entries.";
                          }
                          return null;
                      }),
        { lazy: true },
    );

const data = shallowRef<AdminChangelogListResponse | null>(
    initialChangelog.value ?? adminClientCache.getChangelog("all"),
);

function applyInitialChangelog(next: AdminChangelogListResponse | null | undefined): void {
    if (!next || stateRevision > 0) {
        return;
    }
    if (selectedFilter.value === "all") {
        data.value = next;
    }
    seedClientCache(
        next,
        () => adminClientCache.isChangelogFresh("all", ADMIN_CACHE_TTLS.changelog),
        (v) => adminClientCache.setChangelog("all", v),
    );
}

applyInitialChangelog(initialChangelog.value);
watch(initialChangelog, (next) => {
    applyInitialChangelog(next);
});

const filterTask = useAbortableTask();

const filterTabs = computed<Array<{ id: ChangelogFilter; label: string; count: string }>>(() => [
    { id: "all", label: "All", count: data.value ? formatNumber(data.value.counts.total) : "-" },
    {
        id: "draft",
        label: "Draft",
        count: data.value ? formatNumber(data.value.counts.draft) : "-",
    },
    {
        id: "published",
        label: "Published",
        count: data.value ? formatNumber(data.value.counts.published) : "-",
    },
    {
        id: "archived",
        label: "Archived",
        count: data.value ? formatNumber(data.value.counts.archived) : "-",
    },
]);

const latestPublishedVersion = computed<string | null>(() => {
    const allCached = adminClientCache.getChangelog("all")?.items ?? data.value?.items ?? [];
    for (const item of allCached) {
        if (item.status === "published" && item.version) {
            return item.version;
        }
    }
    for (const item of allCached) {
        if (item.version) {
            return item.version;
        }
    }
    return null;
});

const suggestedVersions = computed(() => suggestNextPrideVersions(latestPublishedVersion.value));

function openGenerateModal(prefillVersion?: string): void {
    generateError.value = null;
    generateVersion.value = prefillVersion ?? suggestedVersions.value.patch;
    generateFromRef.value = "";
    generateNotes.value = "";
    generateModalOpen.value = true;
}

async function loadWorkflowRuns(): Promise<void> {
    await runsTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch("/api/admin/changelog/runs?limit=5", { signal });
            if (handleAuthFailure(res) || !isCurrent() || !res.ok) {
                return;
            }
            const json = (await res.json()) as AdminChangelogRunsResponse;
            if (isCurrent()) {
                runsData.value = json;
            }
        } catch {
            // Non-blocking auxiliary status strip; ignore transient network errors.
        }
    });
}

const highlightedRun = computed<ChangelogWorkflowRun | null>(() => {
    const runs = runsData.value?.runs ?? [];
    if (runs.length === 0) {
        return null;
    }
    const active = runs.find(
        (r) => r.status === "queued" || r.status === "in_progress" || r.status === "requested",
    );
    if (active) {
        return active;
    }
    const latest = runs[0];
    if (
        latest &&
        latest.conclusion &&
        latest.conclusion !== "success" &&
        latest.conclusion !== "skipped"
    ) {
        return latest;
    }
    return null;
});

const highlightedRunActive = computed(() => {
    const r = highlightedRun.value;
    return Boolean(
        r && (r.status === "queued" || r.status === "in_progress" || r.status === "requested"),
    );
});

async function handleGenerateSubmit(): Promise<void> {
    if (generating.value) {
        return;
    }
    generateError.value = null;
    const normalized = normalizeChangelogVersion(generateVersion.value);
    if (!normalized) {
        generateError.value = "Version must follow Pride Versioning (e.g. v1.0.0).";
        return;
    }
    generating.value = true;
    try {
        const res = await fetch("/api/admin/changelog/generate", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({
                version: normalized,
                ...(generateFromRef.value.trim() ? { from_ref: generateFromRef.value.trim() } : {}),
                ...(generateNotes.value.trim() ? { notes: generateNotes.value.trim() } : {}),
            }),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            generateError.value = await readAdminResponseError(
                res,
                "Unable to start GitHub Actions draft workflow.",
            );
            return;
        }
        const dispatched = (await res.json()) as AdminChangelogGenerateResponse;
        generateModalOpen.value = false;
        bannerNotice.value = {
            text: `Started draft generation workflow for ${dispatched.version}. Once Gemini finishes, the draft will appear here and in your review channel.`,
            url: dispatched.actions_url,
            urlLabel: "Open Actions",
            tone: "success",
        };
        void loadWorkflowRuns();
    } catch {
        generateError.value = "Unable to start draft workflow. Check your connection.";
    } finally {
        generating.value = false;
    }
}

async function loadChangelog(filter: ChangelogFilter, force = false): Promise<void> {
    stateRevision++;
    selectedFilter.value = filter;
    confirmDeleteId.value = null;
    errorMessage.value = null;
    const cached = adminClientCache.getChangelog(filter);
    data.value = cached;

    if (!force && cached && adminClientCache.isChangelogFresh(filter, ADMIN_CACHE_TTLS.changelog)) {
        filterTask.abort();
        return;
    }

    await filterTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch(
                `/api/admin/changelog?status=${filter}&limit=100${force ? "&refresh=1" : ""}`,
                { signal },
            );
            if (handleAuthFailure(res) || !isCurrent()) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = "Failed to load changelog entries.";
                return;
            }
            const json = (await res.json()) as AdminChangelogListResponse;
            if (!isCurrent()) {
                return;
            }
            adminClientCache.setChangelog(filter, json);
            if (selectedFilter.value === filter) {
                data.value = json;
            }
        } catch {
            if (isCurrent()) {
                errorMessage.value = "Failed to load changelog entries.";
            }
        }
    });
}

function applyUpdatedItem(
    item: AdminChangelogItem,
    timestamp: string,
    counts?: AdminChangelogListResponse["counts"],
): void {
    stateRevision++;
    filterTask.abort();
    adminClientCache.clearChangelog();
    const current = data.value;
    const filter = selectedFilter.value;
    if (!current || current.status !== filter) {
        void loadChangelog(filter, true);
        return;
    }
    const matches = filter === "all" || item.status === filter;
    const exists = current.items.some((e) => e.id === item.id);
    let nextItems: AdminChangelogItem[];
    if (matches) {
        nextItems = exists
            ? current.items.map((e) => (e.id === item.id ? item : e))
            : [item, ...current.items];
    } else {
        nextItems = current.items.filter((e) => e.id !== item.id);
    }
    const snapshot: AdminChangelogListResponse = {
        ...current,
        timestamp,
        counts: counts ?? current.counts,
        items: nextItems,
    };
    data.value = snapshot;
    adminClientCache.setChangelog(filter, snapshot);
}

function composeWarnings(discordWarning?: string, githubWarning?: string): string {
    const parts: string[] = [];
    if (discordWarning) {
        parts.push(`Discord: ${discordWarning}`);
    }
    if (githubWarning) {
        parts.push(`GitHub: ${githubWarning}`);
    }
    return parts.join(" ");
}

async function setEntryStatus(
    item: AdminChangelogItem,
    nextStatus: ChangelogStatus,
): Promise<void> {
    await updatingIds.run(item.id, async () => {
        errorMessage.value = null;
        bannerNotice.value = null;
        confirmDeleteId.value = null;
        try {
            const res = await fetch("/api/admin/changelog", {
                method: "PATCH",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ id: item.id, status: nextStatus }),
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = await readAdminResponseError(
                    res,
                    "Failed to update changelog status.",
                );
                return;
            }
            const updated = (await res.json()) as AdminChangelogMutationResponse;
            applyUpdatedItem(updated.item, updated.timestamp, updated.counts);
            const warnings = composeWarnings(updated.discord_warning, updated.github_warning);
            if (nextStatus === "published") {
                bannerNotice.value = {
                    text: warnings
                        ? `Published ${updated.item.version} to Web and Atom, with external sync notice: ${warnings}`
                        : `Published ${updated.item.version} across Web, Atom, Discord, and GitHub.`,
                    url: `/changelog#${updated.item.version}`,
                    urlLabel: "Open /changelog",
                    tone: warnings ? "warning" : "success",
                };
            } else {
                bannerNotice.value = {
                    text: `Moved ${updated.item.version} to ${nextStatus}.`,
                    tone: "success",
                };
            }
        } catch {
            errorMessage.value = "Failed to update changelog status.";
        }
    });
}

async function resyncExternal(item: AdminChangelogItem): Promise<void> {
    await resyncingIds.run(item.id, async () => {
        errorMessage.value = null;
        bannerNotice.value = null;
        try {
            const res = await fetch("/api/admin/changelog/resync", {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ id: item.id }),
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = await readAdminResponseError(
                    res,
                    "Failed to resync changelog entry externally.",
                );
                return;
            }
            const result = (await res.json()) as AdminChangelogResyncResponse;
            applyUpdatedItem(result.item, result.timestamp);
            const warnings = composeWarnings(result.discord_warning, result.github_warning);
            bannerNotice.value = {
                text: warnings
                    ? `Resynced ${result.item.version} with warnings: ${warnings}`
                    : `Resynced ${result.item.version} to Discord #announcements, GitHub Release, and Web caches.`,
                url: result.item.github_release_url || `/changelog#${result.item.version}`,
                urlLabel: result.item.github_release_url
                    ? "Open GitHub Release"
                    : "Open /changelog",
                tone: warnings ? "warning" : "success",
            };
        } catch {
            errorMessage.value = "Failed to resync changelog entry externally.";
        }
    });
}

async function deleteEntry(item: AdminChangelogItem): Promise<void> {
    if (item.status === "published") {
        errorMessage.value = "Archive a published entry before deleting it.";
        return;
    }
    await updatingIds.run(item.id, async () => {
        errorMessage.value = null;
        bannerNotice.value = null;
        confirmDeleteId.value = null;
        try {
            const res = await fetch("/api/admin/changelog", {
                method: "DELETE",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ id: item.id }),
            });
            if (handleAuthFailure(res)) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = await readAdminResponseError(
                    res,
                    "Failed to delete changelog entry.",
                );
                return;
            }
            const deleted = (await res.json()) as AdminChangelogDeleteResponse;
            stateRevision++;
            filterTask.abort();
            adminClientCache.clearChangelog();
            const current = data.value;
            if (current && current.status === selectedFilter.value) {
                const snapshot: AdminChangelogListResponse = {
                    ...current,
                    timestamp: deleted.timestamp,
                    counts: deleted.counts,
                    items: current.items.filter((e) => e.id !== item.id),
                };
                data.value = snapshot;
                adminClientCache.setChangelog(selectedFilter.value, snapshot);
            } else {
                void loadChangelog(selectedFilter.value, true);
            }
            bannerNotice.value = { text: `Deleted ${item.version}.`, tone: "success" };
        } catch {
            errorMessage.value = "Failed to delete changelog entry.";
        }
    });
}

async function handlePanelRefresh(): Promise<void> {
    await Promise.all([loadChangelog(selectedFilter.value, true), loadWorkflowRuns()]);
}

onMounted(() => {
    if (
        !initialPending.value &&
        (!data.value ||
            !adminClientCache.isChangelogFresh(selectedFilter.value, ADMIN_CACHE_TTLS.changelog))
    ) {
        void loadChangelog(selectedFilter.value, false);
    }
    void loadWorkflowRuns();
});

const searchQuery = ref("");

const items = computed(() => data.value?.items ?? []);
const filteredItems = computed(() => {
    const q = searchQuery.value.trim().toLowerCase();
    if (!q) {
        return items.value;
    }
    return items.value.filter(
        (item) =>
            item.version.toLowerCase().includes(q) ||
            item.title_ja.toLowerCase().includes(q) ||
            item.title_en.toLowerCase().includes(q) ||
            item.body_ja.toLowerCase().includes(q),
    );
});
const pending = computed(
    () => (initialPending.value || filterTask.loading.value) && data.value === null,
);

const emptyMessage = computed(() => {
    if (searchQuery.value.trim().length > 0) {
        return "No changelog entries match your search.";
    }
    switch (selectedFilter.value) {
        case "draft":
            return "No draft changelog entries right now.";
        case "published":
            return "No published changelog entries yet.";
        case "archived":
            return "No archived changelog entries.";
        default:
            return "No changelog entries yet. Generate a draft with Gemini or create one manually.";
    }
});

interface RowActionMenuItem {
    label: string;
    icon: string;
    disabled?: boolean;
    to?: string;
    target?: string;
    onSelect?: () => void;
}

function buildRowMenuItems(item: AdminChangelogItem): RowActionMenuItem[][] {
    const primaryGroup: RowActionMenuItem[] = [];
    const dangerGroup: RowActionMenuItem[] = [];

    if (item.status === "published") {
        primaryGroup.push(
            {
                label: "Resync external",
                icon: "i-ph-arrows-clockwise",
                disabled: updatingIds.has(item.id) || resyncingIds.has(item.id),
                onSelect: () => {
                    void resyncExternal(item);
                },
            },
            {
                label: "Open /changelog",
                icon: "i-ph-arrow-up-right",
                to: `/changelog#${item.version}`,
                target: "_blank",
            },
        );
        dangerGroup.push({
            label: "Archive",
            icon: "i-ph-archive",
            disabled: updatingIds.has(item.id) || resyncingIds.has(item.id),
            onSelect: () => {
                void setEntryStatus(item, "archived");
            },
        });
    } else if (item.status === "draft") {
        primaryGroup.push({
            label: "Archive",
            icon: "i-ph-archive",
            disabled: updatingIds.has(item.id),
            onSelect: () => {
                void setEntryStatus(item, "archived");
            },
        });
        dangerGroup.push({
            label: "Delete",
            icon: "i-ph-trash",
            disabled: updatingIds.has(item.id),
            onSelect: () => {
                confirmDeleteId.value = item.id;
            },
        });
    } else {
        primaryGroup.push({
            label: "Publish",
            icon: "i-ph-paper-plane-tilt",
            disabled: updatingIds.has(item.id),
            onSelect: () => {
                void setEntryStatus(item, "published");
            },
        });
        dangerGroup.push({
            label: "Delete",
            icon: "i-ph-trash",
            disabled: updatingIds.has(item.id),
            onSelect: () => {
                confirmDeleteId.value = item.id;
            },
        });
    }

    return dangerGroup.length > 0 ? [primaryGroup, dangerGroup] : [primaryGroup];
}

function formatCategory(category: ChangelogCategory): string {
    switch (category) {
        case "feature":
            return "Feature";
        case "improvement":
            return "Improvement";
        case "fix":
            return "Fix";
        case "announcement":
            return "Announcement";
    }
}

function formatCategories(categories: ChangelogCategory[]): string {
    if (!categories || categories.length === 0) {
        return "Feature";
    }
    return categories.map(formatCategory).join(" / ");
}

function statusDotClass(status: ChangelogStatus): string {
    switch (status) {
        case "published":
            return "bg-emerald-500";
        case "draft":
            return "bg-amber-500";
        case "archived":
            return "bg-neutral-400 dark:bg-neutral-600";
    }
}

function hasEnglishTranslation(item: AdminChangelogItem): boolean {
    return item.title_en.trim().length > 0 || item.body_en.trim().length > 0;
}

function leadPreview(item: AdminChangelogItem): string {
    return extractChangelogLeadParagraph(item.body_ja) || item.body_ja;
}
</script>

<template>
    <AdminPanel
        id="changelog"
        title="Changelog"
        :loading="initialPending || filterTask.loading.value || runsTask.loading.value"
        :last-updated="data?.timestamp"
        :flush="true"
        @refresh="handlePanelRefresh"
    >
        <template #controls>
            <UButton
                to="/changelog"
                target="_blank"
                external
                color="neutral"
                variant="outline"
                size="sm"
                trailing-icon="i-ph-arrow-up-right"
                label="Public page"
            />
            <UButton
                color="neutral"
                variant="outline"
                size="sm"
                icon="i-ph-sparkle"
                label="Generate draft"
                @click="openGenerateModal()"
            />
            <UButton
                to="/admin/changelog/new"
                color="primary"
                variant="solid"
                size="sm"
                icon="i-ph-plus"
                label="New entry"
            />
        </template>

        <div
            v-if="errorMessage"
            role="alert"
            class="flex items-start gap-3 border-b border-neutral-200 bg-neutral-50/70 px-4 py-3 text-[13px]/5 text-neutral-900 sm:px-6 dark:border-neutral-800 dark:bg-neutral-900/50 dark:text-neutral-100"
        >
            <UIcon
                name="i-ph-warning-circle"
                class="mt-0.5 size-4 shrink-0 text-rose-600 dark:text-rose-400"
            />
            <span class="min-w-0 flex-1">{{ errorMessage }}</span>
        </div>

        <div
            v-if="bannerNotice"
            role="status"
            class="flex flex-wrap items-center justify-between gap-3 border-b border-neutral-200 bg-neutral-50/70 px-4 py-3 text-[13px]/5 text-neutral-900 sm:px-6 dark:border-neutral-800 dark:bg-neutral-900/50 dark:text-neutral-100"
        >
            <div class="flex min-w-0 items-start gap-2.5">
                <UIcon
                    :name="bannerNotice.tone === 'warning' ? 'i-ph-warning' : 'i-ph-check-circle'"
                    class="mt-0.5 size-4 shrink-0"
                    :class="
                        bannerNotice.tone === 'warning'
                            ? 'text-amber-600 dark:text-amber-400'
                            : 'text-emerald-600 dark:text-emerald-400'
                    "
                />
                <span class="min-w-0">{{ bannerNotice.text }}</span>
            </div>
            <UButton
                v-if="bannerNotice.url"
                :to="bannerNotice.url"
                target="_blank"
                external
                color="neutral"
                variant="outline"
                size="xs"
                trailing-icon="i-ph-arrow-up-right"
                :label="bannerNotice.urlLabel ?? 'Open /changelog'"
            />
        </div>

        <div
            v-if="highlightedRun"
            role="status"
            class="flex flex-wrap items-center justify-between gap-3 border-b border-neutral-200 bg-neutral-50/70 px-4 py-3 text-[13px]/5 text-neutral-900 sm:px-6 dark:border-neutral-800 dark:bg-neutral-900/50 dark:text-neutral-100"
        >
            <div class="flex min-w-0 items-start gap-2.5">
                <UIcon
                    :name="highlightedRunActive ? 'i-ph-spinner-gap' : 'i-ph-warning-circle'"
                    class="mt-0.5 size-4 shrink-0"
                    :class="
                        highlightedRunActive
                            ? 'animate-spin text-amber-600 dark:text-amber-400'
                            : 'text-rose-600 dark:text-rose-400'
                    "
                />
                <div class="min-w-0">
                    <p class="font-medium text-neutral-950 dark:text-white">
                        {{
                            highlightedRunActive
                                ? `Draft generation in progress (#${highlightedRun.run_number})`
                                : `Draft generation failed (#${highlightedRun.run_number})`
                        }}
                    </p>
                    <p class="text-[12px]/4 text-neutral-600 dark:text-neutral-400">
                        {{
                            highlightedRunActive
                                ? `${highlightedRun.display_title} · started ${formatDateTime(highlightedRun.created_at, timeZone)}`
                                : `${highlightedRun.display_title} (${highlightedRun.conclusion}) · ${formatDateTime(highlightedRun.updated_at, timeZone)}. No fallback draft was created.`
                        }}
                    </p>
                </div>
            </div>
            <div class="flex shrink-0 items-center gap-2">
                <UButton
                    :to="highlightedRun.html_url"
                    target="_blank"
                    external
                    color="neutral"
                    variant="outline"
                    size="xs"
                    trailing-icon="i-ph-arrow-up-right"
                    label="Actions log"
                />
                <UButton
                    v-if="!highlightedRunActive"
                    color="primary"
                    variant="solid"
                    size="xs"
                    icon="i-ph-arrow-counter-clockwise"
                    label="Retry"
                    @click="openGenerateModal()"
                />
            </div>
        </div>

        <AdminTabbedCard
            :model-value="selectedFilter"
            :tabs="filterTabs"
            label="Filter changelog status"
            id-prefix="cl"
            :flush="true"
            body-class="p-0"
            min-height-class="min-h-0"
            @update:model-value="loadChangelog($event)"
        >
            <template #controls>
                <UInput
                    v-model="searchQuery"
                    icon="i-ph-magnifying-glass"
                    placeholder="Search version or title..."
                    aria-label="Search changelog entries"
                    size="sm"
                    class="w-48 sm:w-56"
                />
            </template>

            <div v-if="pending" class="space-y-3 p-4 sm:p-6" aria-hidden="true">
                <USkeleton class="h-24 w-full rounded-lg" />
                <USkeleton class="h-24 w-full rounded-lg" />
            </div>

            <AdminEmptyState
                v-else-if="filteredItems.length === 0"
                figure="drawer"
                figure-label="No changelog entries"
                :description="emptyMessage"
                padding-class="py-12 px-4"
            >
                <template v-if="searchQuery.trim().length === 0" #actions>
                    <div class="flex flex-wrap items-center justify-center gap-2">
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-sparkle"
                            label="Generate draft"
                            @click="openGenerateModal()"
                        />
                        <UButton
                            to="/admin/changelog/new"
                            color="primary"
                            variant="solid"
                            size="sm"
                            icon="i-ph-plus"
                            label="New entry"
                        />
                    </div>
                </template>
            </AdminEmptyState>

            <ul v-else class="divide-y divide-neutral-200/80 dark:divide-neutral-800/80">
                <li
                    v-for="item in filteredItems"
                    :key="item.id"
                    class="grid grid-cols-1 gap-4 px-4 py-4 transition-colors hover:bg-neutral-50/60 sm:px-6 md:grid-cols-[10.5rem_minmax(0,1fr)_auto] md:items-start md:gap-6 dark:hover:bg-neutral-900/30"
                >
                    <!-- Left: Version & Status Spine -->
                    <div class="flex flex-wrap items-baseline gap-x-2.5 gap-y-1 md:flex-col">
                        <div class="flex items-center gap-2">
                            <span
                                class="size-2 shrink-0 rounded-full"
                                :class="statusDotClass(item.status)"
                                aria-hidden="true"
                            />
                            <code
                                class="font-id text-[15px]/6 font-semibold tracking-tight text-neutral-950 dark:text-white"
                            >
                                {{ item.version }}
                            </code>
                        </div>
                        <div
                            class="flex items-center gap-1.5 text-[12px]/4 capitalize text-neutral-600 dark:text-neutral-400"
                        >
                            <span>{{ item.status }}</span>
                            <template v-if="item.publish_seq > 0">
                                <span aria-hidden="true">·</span>
                                <span class="font-id normal-case">seq #{{ item.publish_seq }}</span>
                            </template>
                        </div>
                        <p
                            class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{
                                item.published_at
                                    ? formatDateTime(item.published_at, timeZone)
                                    : formatDateTime(item.updated_at, timeZone)
                            }}
                        </p>
                    </div>

                    <!-- Center: Bilingual Editorial Body & Delivery Meta -->
                    <div class="min-w-0">
                        <div
                            class="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                        >
                            <span class="font-medium text-neutral-700 dark:text-neutral-300">
                                {{ formatCategories(item.categories) }}
                            </span>
                            <span aria-hidden="true">·</span>
                            <span>
                                {{ item.notify_on_join ? "/join notice" : "Web & menu only" }}
                            </span>
                            <span aria-hidden="true">·</span>
                            <span>
                                {{ hasEnglishTranslation(item) ? "JA + EN" : "JA only" }}
                            </span>
                        </div>

                        <h3
                            class="mt-1 text-[15px]/6 font-semibold tracking-tight text-neutral-950 dark:text-white"
                        >
                            <NuxtLink
                                :to="`/admin/changelog/${item.id}`"
                                class="hover:underline underline-offset-3 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                            >
                                {{ item.title_ja }}
                            </NuxtLink>
                        </h3>
                        <p
                            v-if="item.title_en"
                            class="mt-0.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                        >
                            {{ item.title_en }}
                        </p>

                        <p
                            class="mt-1.5 line-clamp-2 max-w-[65ch] text-[13px]/5 text-neutral-600 dark:text-neutral-400"
                        >
                            {{ leadPreview(item) }}
                        </p>

                        <div
                            v-if="
                                item.announce_message_id ||
                                item.github_release_url ||
                                item.external_synced_at
                            "
                            class="mt-2 flex flex-wrap items-center gap-x-2.5 gap-y-1 text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            <span v-if="item.announce_message_id">Discord posted</span>
                            <a
                                v-if="item.github_release_url"
                                :href="item.github_release_url"
                                target="_blank"
                                rel="noopener noreferrer"
                                class="text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                            >
                                GitHub Release ↗
                            </a>
                            <span v-if="item.external_synced_at">
                                Synced {{ formatDateTime(item.external_synced_at, timeZone) }}
                            </span>
                        </div>
                    </div>

                    <!-- Right: Streamlined Primary Actions + Overflow Menu -->
                    <div class="flex shrink-0 flex-wrap items-center gap-2">
                        <template v-if="confirmDeleteId === item.id">
                            <UButton
                                color="error"
                                variant="solid"
                                size="sm"
                                label="Confirm delete"
                                :loading="updatingIds.has(item.id)"
                                @click="deleteEntry(item)"
                            />
                            <UButton
                                color="neutral"
                                variant="ghost"
                                size="sm"
                                label="Keep"
                                :disabled="updatingIds.has(item.id)"
                                @click="confirmDeleteId = null"
                            />
                        </template>
                        <template v-else>
                            <UButton
                                :to="`/admin/changelog/${item.id}`"
                                color="neutral"
                                variant="outline"
                                size="sm"
                                icon="i-ph-pencil-simple"
                                label="Edit"
                            />

                            <UButton
                                v-if="item.status === 'draft'"
                                color="primary"
                                variant="solid"
                                size="sm"
                                icon="i-ph-paper-plane-tilt"
                                label="Publish"
                                :loading="updatingIds.has(item.id)"
                                @click="setEntryStatus(item, 'published')"
                            />

                            <UDropdownMenu
                                :items="buildRowMenuItems(item)"
                                :content="{ align: 'end' }"
                            >
                                <UButton
                                    color="neutral"
                                    variant="ghost"
                                    size="sm"
                                    square
                                    icon="i-ph-dots-three"
                                    :loading="resyncingIds.has(item.id)"
                                    :disabled="updatingIds.has(item.id)"
                                    aria-label="More entry actions"
                                    class="touch-target"
                                />
                            </UDropdownMenu>
                        </template>
                    </div>
                </li>
            </ul>
        </AdminTabbedCard>

        <UModal
            v-model:open="generateModalOpen"
            title="Generate changelog draft"
            description="Dispatches the GitHub Actions workflow using Gemini to draft bilingual release notes from commits and PRs since the previous tag."
            :ui="{ content: 'max-w-lg' }"
        >
            <template #body>
                <form
                    id="generate-changelog-form"
                    class="space-y-4"
                    @submit.prevent="handleGenerateSubmit"
                >
                    <UAlert
                        v-if="generateError"
                        color="error"
                        variant="subtle"
                        icon="i-ph-warning-circle"
                        :description="generateError"
                    />

                    <div>
                        <div class="mb-1.5 flex flex-wrap items-baseline justify-between gap-2">
                            <label
                                for="gen-version"
                                class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Target version
                            </label>
                            <div
                                v-if="!suggestedVersions.initial"
                                class="flex items-center gap-2 text-[12px]/4"
                            >
                                <span class="text-neutral-500 dark:text-neutral-400">
                                    Pride bump:
                                </span>
                                <button
                                    type="button"
                                    class="font-id cursor-pointer text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                                    @click="generateVersion = suggestedVersions.patch"
                                >
                                    Patch ({{ suggestedVersions.patch }})
                                </button>
                                <button
                                    type="button"
                                    class="font-id cursor-pointer text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                                    @click="generateVersion = suggestedVersions.minor"
                                >
                                    Minor ({{ suggestedVersions.minor }})
                                </button>
                                <button
                                    type="button"
                                    class="font-id cursor-pointer text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                                    @click="generateVersion = suggestedVersions.major"
                                >
                                    Major ({{ suggestedVersions.major }})
                                </button>
                            </div>
                        </div>
                        <UInput
                            id="gen-version"
                            v-model="generateVersion"
                            placeholder="v1.0.0"
                            class="font-id w-full"
                            size="sm"
                        />
                    </div>

                    <div>
                        <label
                            for="gen-from-ref"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            From Git ref
                            <span class="font-normal text-neutral-500 dark:text-neutral-400">
                                (optional, defaults to latest v* tag)
                            </span>
                        </label>
                        <UInput
                            id="gen-from-ref"
                            v-model="generateFromRef"
                            placeholder="Leave blank for automatic range"
                            class="font-id w-full"
                            size="sm"
                        />
                    </div>

                    <div>
                        <label
                            for="gen-notes"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Operator hints
                            <span class="font-normal text-neutral-500 dark:text-neutral-400">
                                (optional)
                            </span>
                        </label>
                        <UTextarea
                            id="gen-notes"
                            v-model="generateNotes"
                            :rows="3"
                            placeholder="Highlight specific changes or tone notes for the draft..."
                            class="w-full"
                            size="sm"
                        />
                    </div>

                    <p class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                        If Gemini is unavailable, the workflow fails cleanly without saving a
                        fallback draft and sends an alert to your official review channel.
                    </p>
                </form>
            </template>

            <template #footer>
                <div class="flex w-full justify-end gap-2">
                    <UButton
                        color="neutral"
                        variant="outline"
                        size="sm"
                        label="Cancel"
                        :disabled="generating"
                        @click="generateModalOpen = false"
                    />
                    <UButton
                        type="submit"
                        form="generate-changelog-form"
                        color="primary"
                        variant="solid"
                        size="sm"
                        icon="i-ph-sparkle"
                        label="Start generation"
                        :loading="generating"
                    />
                </div>
            </template>
        </UModal>
    </AdminPanel>
</template>
