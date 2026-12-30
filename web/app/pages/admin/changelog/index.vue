<script setup lang="ts">
import type {
    AdminChangelogDeleteResponse,
    AdminChangelogGenerateResponse,
    AdminChangelogItem,
    AdminChangelogListResponse,
    AdminChangelogMutationResponse,
    AdminChangelogResyncResponse,
    AdminChangelogRunsResponse,
    ChangelogFilter,
    ChangelogStatus,
    ChangelogWorkflowRun,
} from "~~/shared/types/voicett";
import { suggestNextPrideVersions } from "~~/shared/utils/changelog-text";
import { formatNumber } from "~~/shared/utils/format";

import { adminClientCache } from "~/utils/admin-cache";
import {
    ADMIN_CACHE_TTLS,
    ADMIN_DEDUP_KEYS,
    readAdminResponseError,
} from "~/utils/admin-resources";
import type { ChangelogNotice } from "~/utils/changelog-notice";
import {
    buildChangelogPublishedNotice,
    buildChangelogResyncNotice,
    useChangelogFlashNotice,
} from "~/utils/changelog-notice";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Changelog - voicett",
});

const selectedFilter = ref<ChangelogFilter>("all");
const errorMessage = ref<string | null>(null);
const flashNotice = useChangelogFlashNotice();
const bannerNotice = ref<ChangelogNotice | null>(flashNotice.value);
if (flashNotice.value) {
    flashNotice.value = null;
}

const updatingIds = useBusySet<number>();
const resyncingIds = useBusySet<number>();
const confirmDeleteId = ref<number | null>(null);

const generateModalOpen = ref(false);
const generatePrefillVersion = ref<string | undefined>(undefined);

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
    generatePrefillVersion.value = prefillVersion;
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

function handleGenerateDispatched(dispatched: AdminChangelogGenerateResponse): void {
    bannerNotice.value = {
        text: `Started draft generation workflow for ${dispatched.version}. Once Gemini finishes, the draft will appear here and in your review channel.`,
        url: dispatched.actions_url,
        urlLabel: "Open Actions",
        tone: "success",
    };
    void loadWorkflowRuns();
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
            bannerNotice.value =
                nextStatus === "published"
                    ? buildChangelogPublishedNotice(updated.item.version, updated, "publish")
                    : {
                          text: `Moved ${updated.item.version} to ${nextStatus}.`,
                          tone: "success",
                      };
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
            bannerNotice.value = buildChangelogResyncNotice(result.item, result);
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

        <AdminFlushBanner v-if="errorMessage" tone="error" :description="errorMessage" />

        <AdminFlushBanner
            v-if="bannerNotice"
            :tone="bannerNotice.tone === 'warning' ? 'warning' : 'success'"
            :description="bannerNotice.text"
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
                    :label="bannerNotice.urlLabel ?? 'Open /changelog'"
                />
            </template>
        </AdminFlushBanner>

        <AdminChangelogRunsBanner
            v-if="highlightedRun"
            :run="highlightedRun"
            :time-zone="timeZone"
            @retry="openGenerateModal()"
        />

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
                <AdminChangelogEntryRow
                    v-for="item in filteredItems"
                    :key="item.id"
                    :item="item"
                    :time-zone="timeZone"
                    :updating="updatingIds.has(item.id)"
                    :resyncing="resyncingIds.has(item.id)"
                    :confirming-delete="confirmDeleteId === item.id"
                    @set-status="setEntryStatus"
                    @resync="resyncExternal"
                    @request-delete="confirmDeleteId = $event"
                    @cancel-delete="confirmDeleteId = null"
                    @confirm-delete="deleteEntry"
                />
            </ul>
        </AdminTabbedCard>

        <AdminChangelogGenerateModal
            v-model:open="generateModalOpen"
            :suggested-versions="suggestedVersions"
            :prefill-version="generatePrefillVersion"
            @dispatched="handleGenerateDispatched"
        />
    </AdminPanel>
</template>
