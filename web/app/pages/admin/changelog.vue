<script setup lang="ts">
import type {
    AdminChangelogDeleteResponse,
    AdminChangelogItem,
    AdminChangelogListResponse,
    AdminChangelogMutationResponse,
    ChangelogCategory,
    ChangelogFilter,
    ChangelogStatus,
} from "~~/shared/types/voicett";
import { formatDateTime, formatNumber } from "~~/shared/utils/format";

import type { ChangelogEditorSubmitPayload } from "~/components/admin/changelog/EditorSlideover.vue";
import { adminClientCache } from "~/utils/admin-cache";

definePageMeta({
    auth: "user",
});

useHead({
    title: "Changelog - voicett",
});

const CHANGELOG_CACHE_TTL_MS = 15_000;

const selectedFilter = ref<ChangelogFilter>("all");
const errorMessage = ref<string | null>(null);
const bannerNotice = ref<{ text: string; url?: string } | null>(null);
const updatingIds = useBusySet<number>();

const editorOpen = ref(false);
const editorEntry = ref<AdminChangelogItem | null>(null);
const editorSubmitting = ref(false);
const editorError = ref<string | null>(null);
const confirmDeleteId = ref<number | null>(null);
let editorGeneration = 0;

watch(editorOpen, (open) => {
    if (!open) {
        editorGeneration++;
    }
});

const { timeZone } = useAdminTimeZone();
const tabElements = new Map<ChangelogFilter, HTMLButtonElement>();

function setTabRef(id: ChangelogFilter, el: unknown): void {
    if (el instanceof HTMLButtonElement) {
        tabElements.set(id, el);
    } else {
        tabElements.delete(id);
    }
}

const reqFetch = useRequestFetch();
const { handleAuthFailure, handleFetchError } = useAdminAuth();
let stateRevision = 0;

const { data: initialChangelog, pending: initialPending } =
    await useAsyncData<AdminChangelogListResponse | null>(
        "admin-changelog-all",
        () =>
            adminClientCache.isChangelogFresh("all", CHANGELOG_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getChangelog("all"))
                : adminClientCache
                      .dedup("changelog:all:100", () =>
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
        () => adminClientCache.isChangelogFresh("all", CHANGELOG_CACHE_TTL_MS),
        (v) => adminClientCache.setChangelog("all", v),
    );
}

applyInitialChangelog(initialChangelog.value);
watch(initialChangelog, (next) => {
    applyInitialChangelog(next);
});

const filterTask = useAbortableTask();

const filterTabs = computed(() => [
    { id: "all" as const, label: "All", count: data.value?.counts.total ?? null },
    { id: "draft" as const, label: "Draft", count: data.value?.counts.draft ?? null },
    { id: "published" as const, label: "Published", count: data.value?.counts.published ?? null },
    { id: "archived" as const, label: "Archived", count: data.value?.counts.archived ?? null },
]);

function onTabKeyDown(event: KeyboardEvent, idx: number): void {
    const tabs = filterTabs.value;
    let nextIdx: number | null = null;
    if (event.key === "ArrowRight") {
        nextIdx = (idx + 1) % tabs.length;
    } else if (event.key === "ArrowLeft") {
        nextIdx = (idx - 1 + tabs.length) % tabs.length;
    } else if (event.key === "Home") {
        nextIdx = 0;
    } else if (event.key === "End") {
        nextIdx = tabs.length - 1;
    }
    if (nextIdx === null) {
        return;
    }
    event.preventDefault();
    const target = tabs[nextIdx];
    if (!target) {
        return;
    }
    tabElements.get(target.id)?.focus();
    void loadChangelog(target.id);
}

async function loadChangelog(filter: ChangelogFilter, force = false): Promise<void> {
    stateRevision++;
    selectedFilter.value = filter;
    confirmDeleteId.value = null;
    errorMessage.value = null;
    const cached = adminClientCache.getChangelog(filter);
    data.value = cached;

    if (!force && cached && adminClientCache.isChangelogFresh(filter, CHANGELOG_CACHE_TTL_MS)) {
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

function openNewEditor(): void {
    editorGeneration++;
    editorEntry.value = null;
    editorSubmitting.value = false;
    editorError.value = null;
    editorOpen.value = true;
}

function openEditEditor(item: AdminChangelogItem): void {
    editorGeneration++;
    editorEntry.value = item;
    editorSubmitting.value = false;
    editorError.value = null;
    editorOpen.value = true;
}

function applyMutationResult(result: AdminChangelogMutationResponse): void {
    stateRevision++;
    filterTask.abort();
    adminClientCache.clearChangelog();
    const current = data.value;
    const filter = selectedFilter.value;
    if (!current || current.status !== filter) {
        void loadChangelog(filter, true);
        return;
    }
    const matches = filter === "all" || result.item.status === filter;
    const exists = current.items.some((e) => e.id === result.item.id);
    let nextItems: AdminChangelogItem[];
    if (matches) {
        nextItems = exists
            ? current.items.map((e) => (e.id === result.item.id ? result.item : e))
            : [result.item, ...current.items];
    } else {
        nextItems = current.items.filter((e) => e.id !== result.item.id);
    }
    const snapshot: AdminChangelogListResponse = {
        ...current,
        timestamp: result.timestamp,
        counts: result.counts,
        items: nextItems,
    };
    data.value = snapshot;
    adminClientCache.setChangelog(filter, snapshot);
}

async function handleEditorSubmit(payload: ChangelogEditorSubmitPayload): Promise<void> {
    if (editorSubmitting.value) {
        return;
    }
    const myGen = editorGeneration;
    editorSubmitting.value = true;
    editorError.value = null;
    bannerNotice.value = null;

    const isUpdate = typeof payload.id === "number";
    try {
        const res = await fetch("/api/admin/changelog", {
            method: isUpdate ? "PATCH" : "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(payload),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            const errBody = (await res.json().catch(() => null)) as { message?: string } | null;
            if (myGen === editorGeneration) {
                editorError.value = errBody?.message ?? "Failed to save changelog entry.";
            }
            return;
        }
        const saved = (await res.json()) as AdminChangelogMutationResponse;
        applyMutationResult(saved);
        if (myGen === editorGeneration) {
            editorOpen.value = false;
        }
        bannerNotice.value =
            saved.item.status === "published"
                ? {
                      text: `Published "${saved.item.slug}" and refreshed public /changelog caches.`,
                      url: `/changelog#entry-${saved.item.slug}`,
                  }
                : {
                      text: isUpdate
                          ? `Saved changes to "${saved.item.slug}".`
                          : `Created draft "${saved.item.slug}".`,
                  };
    } catch {
        if (myGen === editorGeneration) {
            editorError.value = "Failed to save changelog entry. Check your connection.";
        }
    } finally {
        if (myGen === editorGeneration) {
            editorSubmitting.value = false;
        }
    }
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
                const errBody = (await res.json().catch(() => null)) as { message?: string } | null;
                errorMessage.value = errBody?.message ?? "Failed to update changelog status.";
                return;
            }
            const updated = (await res.json()) as AdminChangelogMutationResponse;
            applyMutationResult(updated);
            bannerNotice.value =
                nextStatus === "published"
                    ? {
                          text: `Published "${updated.item.slug}" and refreshed public /changelog caches.`,
                          url: `/changelog#entry-${updated.item.slug}`,
                      }
                    : {
                          text: `Moved "${updated.item.slug}" to ${nextStatus}.`,
                      };
        } catch {
            errorMessage.value = "Failed to update changelog status.";
        }
    });
}

async function deleteEntry(item: AdminChangelogItem): Promise<void> {
    const surfaceDeleteError = (msg: string): void => {
        if (editorOpen.value && editorEntry.value?.id === item.id) {
            editorError.value = msg;
        } else {
            errorMessage.value = msg;
        }
    };
    if (item.status === "published") {
        surfaceDeleteError("Archive a published entry before deleting it.");
        return;
    }
    await updatingIds.run(item.id, async () => {
        errorMessage.value = null;
        if (editorOpen.value && editorEntry.value?.id === item.id) {
            editorError.value = null;
        }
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
                const errBody = (await res.json().catch(() => null)) as { message?: string } | null;
                surfaceDeleteError(errBody?.message ?? "Failed to delete changelog entry.");
                return;
            }
            const deleted = (await res.json()) as AdminChangelogDeleteResponse;
            stateRevision++;
            filterTask.abort();
            adminClientCache.clearChangelog();
            if (editorEntry.value?.id === item.id) {
                editorOpen.value = false;
            }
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
            bannerNotice.value = { text: `Deleted "${item.slug}".` };
        } catch {
            surfaceDeleteError("Failed to delete changelog entry.");
        }
    });
}

onMounted(() => {
    if (
        !initialPending.value &&
        (!data.value ||
            !adminClientCache.isChangelogFresh(selectedFilter.value, CHANGELOG_CACHE_TTL_MS))
    ) {
        void loadChangelog(selectedFilter.value, false);
    }
});

const items = computed(() => data.value?.items ?? []);
const pending = computed(
    () => (initialPending.value || filterTask.loading.value) && data.value === null,
);

const emptyMessage = computed(() => {
    switch (selectedFilter.value) {
        case "draft":
            return "No draft changelog entries right now.";
        case "published":
            return "No published changelog entries yet.";
        case "archived":
            return "No archived changelog entries.";
        default:
            return "No changelog entries yet. Create one here or draft via MCP.";
    }
});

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
    return (
        item.title_en.trim().length > 0 ||
        item.summary_en.trim().length > 0 ||
        item.body_en.trim().length > 0
    );
}
</script>

<template>
    <AdminPanel
        id="changelog"
        title="Changelog"
        :loading="initialPending || filterTask.loading.value"
        :last-updated="data?.timestamp"
        @refresh="loadChangelog(selectedFilter, true)"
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
                class="bg-white dark:bg-neutral-950"
            />
            <UButton
                color="primary"
                variant="solid"
                size="sm"
                icon="i-ph-plus"
                label="New entry"
                @click="openNewEditor"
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
                    label="Open /changelog"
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
                    aria-label="Filter changelog status"
                    class="-mb-px flex items-center gap-5 overflow-x-auto"
                >
                    <button
                        v-for="(tab, idx) in filterTabs"
                        :id="`cl-tab-${tab.id}`"
                        :key="tab.id"
                        :ref="(el) => setTabRef(tab.id, el)"
                        type="button"
                        role="tab"
                        :aria-selected="selectedFilter === tab.id"
                        :aria-controls="`cl-panel-${tab.id}`"
                        :tabindex="selectedFilter === tab.id ? 0 : -1"
                        class="inline-flex shrink-0 cursor-pointer items-baseline gap-1.5 border-b-2 pt-1 pb-3 text-[14px] font-medium transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-neutral-900 focus-visible:outline-none dark:focus-visible:ring-white"
                        :class="
                            selectedFilter === tab.id
                                ? 'border-neutral-950 text-neutral-950 dark:border-white dark:text-white'
                                : 'border-transparent text-neutral-500 hover:text-neutral-900 dark:text-neutral-400 dark:hover:text-neutral-100'
                        "
                        @click="loadChangelog(tab.id)"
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
                    Japanese required · English optional
                </span>
            </div>

            <div
                :id="`cl-panel-${selectedFilter}`"
                role="tabpanel"
                :aria-labelledby="`cl-tab-${selectedFilter}`"
                class="flex-1 p-5"
            >
                <div v-if="pending" class="space-y-3" aria-hidden="true">
                    <USkeleton class="h-24 w-full rounded-lg" />
                    <USkeleton class="h-24 w-full rounded-lg" />
                </div>

                <AdminEmptyState
                    v-else-if="items.length === 0"
                    figure="drawer"
                    figure-label="No changelog entries"
                    :description="emptyMessage"
                    padding-class="py-12"
                />

                <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                    <li
                        v-for="item in items"
                        :key="item.id"
                        class="flex flex-col justify-between gap-4 py-4 first:pt-0.5 last:pb-0.5 sm:flex-row sm:items-start"
                    >
                        <div class="min-w-0 flex-1">
                            <div
                                class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[12.5px] text-neutral-500 dark:text-neutral-400"
                            >
                                <span
                                    class="inline-flex items-center gap-1.5 font-medium capitalize text-neutral-950 dark:text-white"
                                >
                                    <span
                                        class="size-1.5 rounded-full"
                                        :class="statusDotClass(item.status)"
                                    />
                                    <span>{{ item.status }}</span>
                                </span>
                                <span aria-hidden="true">·</span>
                                <span class="text-neutral-700 dark:text-neutral-300">
                                    {{ formatCategory(item.category) }}
                                </span>
                                <template v-if="item.version">
                                    <span aria-hidden="true">·</span>
                                    <code
                                        class="font-mono text-[12px] text-neutral-700 dark:text-neutral-300"
                                    >
                                        {{ item.version }}
                                    </code>
                                </template>
                                <span aria-hidden="true">·</span>
                                <code class="font-mono text-[12px]">{{ item.slug }}</code>
                                <template v-if="item.publish_seq > 0">
                                    <span aria-hidden="true">·</span>
                                    <span class="font-mono text-[12px] tabular-nums">
                                        seq #{{ item.publish_seq }}
                                    </span>
                                </template>
                                <span aria-hidden="true">·</span>
                                <span>
                                    {{ item.notify_on_join ? "/join notice" : "Web/menu only" }}
                                </span>
                                <span aria-hidden="true">·</span>
                                <span>
                                    {{ hasEnglishTranslation(item) ? "JA + EN" : "JA only" }}
                                </span>
                            </div>

                            <h3
                                class="mt-1.5 text-[15px] font-semibold text-neutral-950 dark:text-white"
                            >
                                {{ item.title_ja }}
                            </h3>
                            <p
                                v-if="item.title_en"
                                class="mt-0.5 text-[13px] text-neutral-600 dark:text-neutral-400"
                            >
                                {{ item.title_en }}
                            </p>

                            <p
                                class="mt-1.5 max-w-[68ch] whitespace-pre-line text-[13.5px] leading-relaxed text-neutral-700 dark:text-neutral-300"
                            >
                                {{ item.summary_ja }}
                            </p>

                            <p
                                class="mt-2 text-[12px] tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                <template v-if="item.published_at">
                                    Published {{ formatDateTime(item.published_at, timeZone) }} ·
                                </template>
                                Updated {{ formatDateTime(item.updated_at, timeZone) }}
                            </p>
                        </div>

                        <div class="flex shrink-0 flex-wrap items-center gap-2">
                            <UButton
                                color="neutral"
                                variant="outline"
                                size="sm"
                                icon="i-ph-pencil-simple"
                                label="Edit"
                                class="bg-white dark:bg-neutral-950"
                                @click="openEditEditor(item)"
                            />

                            <UButton
                                v-if="item.status !== 'published'"
                                color="neutral"
                                variant="outline"
                                size="sm"
                                icon="i-ph-paper-plane-tilt"
                                label="Publish"
                                :loading="updatingIds.has(item.id)"
                                class="bg-white dark:bg-neutral-950"
                                @click="setEntryStatus(item, 'published')"
                            />
                            <UButton
                                v-else
                                color="neutral"
                                variant="outline"
                                size="sm"
                                icon="i-ph-archive"
                                label="Archive"
                                :loading="updatingIds.has(item.id)"
                                class="bg-white dark:bg-neutral-950"
                                @click="setEntryStatus(item, 'archived')"
                            />

                            <template v-if="item.status !== 'published'">
                                <UButton
                                    v-if="confirmDeleteId === item.id"
                                    color="error"
                                    variant="solid"
                                    size="sm"
                                    label="Confirm delete"
                                    :loading="updatingIds.has(item.id)"
                                    @click="deleteEntry(item)"
                                />
                                <UButton
                                    v-else
                                    color="neutral"
                                    variant="ghost"
                                    size="sm"
                                    icon="i-ph-trash"
                                    aria-label="Delete entry"
                                    :disabled="updatingIds.has(item.id)"
                                    @click="confirmDeleteId = item.id"
                                />
                            </template>
                        </div>
                    </li>
                </ul>
            </div>
        </section>

        <AdminChangelogEditorSlideover
            v-model:open="editorOpen"
            :entry="editorEntry"
            :submitting="editorSubmitting"
            :deleting="editorEntry ? updatingIds.has(editorEntry.id) : false"
            :error-message="editorError"
            @submit="handleEditorSubmit"
            @delete="deleteEntry"
        />
    </AdminPanel>
</template>
