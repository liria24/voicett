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

definePageMeta({
    auth: "user",
});

useHead({
    title: "Changelog - voicett",
});

const CHANGELOG_CACHE_TTL_MS = 15_000;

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
            const errBody = (await res.json().catch(() => null)) as {
                message?: string;
                data?: { message?: string };
            } | null;
            generateError.value =
                errBody?.data?.message ||
                errBody?.message ||
                "Unable to start GitHub Actions draft workflow.";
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
                const errBody = (await res.json().catch(() => null)) as { message?: string } | null;
                errorMessage.value = errBody?.message ?? "Failed to update changelog status.";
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
                const errBody = (await res.json().catch(() => null)) as { message?: string } | null;
                errorMessage.value =
                    errBody?.message ?? "Failed to resync changelog entry externally.";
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
                const errBody = (await res.json().catch(() => null)) as { message?: string } | null;
                errorMessage.value = errBody?.message ?? "Failed to delete changelog entry.";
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
            !adminClientCache.isChangelogFresh(selectedFilter.value, CHANGELOG_CACHE_TTL_MS))
    ) {
        void loadChangelog(selectedFilter.value, false);
    }
    void loadWorkflowRuns();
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
            return "No changelog entries yet. Generate a draft with Gemini or create one manually.";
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

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            icon="i-ph-warning-circle"
            :description="errorMessage"
            class="mb-6"
        />

        <UAlert
            v-if="bannerNotice"
            :color="bannerNotice.tone === 'warning' ? 'warning' : 'success'"
            variant="subtle"
            :icon="bannerNotice.tone === 'warning' ? 'i-ph-warning' : 'i-ph-check-circle'"
            :description="bannerNotice.text"
            :ui="{
                root: 'flex-col items-stretch gap-3 md:flex-row md:items-center md:justify-between md:gap-4',
                actions: 'mt-0 ps-7 md:ps-0 shrink-0',
            }"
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
                    :label="bannerNotice.urlLabel ?? 'Open /changelog'"
                />
            </template>
        </UAlert>

        <UAlert
            v-if="highlightedRun"
            :color="highlightedRunActive ? 'warning' : 'error'"
            variant="subtle"
            :icon="highlightedRunActive ? 'i-ph-spinner-gap' : 'i-ph-warning-circle'"
            :title="
                highlightedRunActive
                    ? `Draft generation in progress (#${highlightedRun.run_number})`
                    : `Draft generation failed (#${highlightedRun.run_number})`
            "
            :description="
                highlightedRunActive
                    ? `${highlightedRun.display_title} · started ${formatDateTime(highlightedRun.created_at, timeZone)}`
                    : `${highlightedRun.display_title} (${highlightedRun.conclusion}) · ${formatDateTime(highlightedRun.updated_at, timeZone)}. No fallback draft was created.`
            "
            :ui="{
                root: 'flex-col items-stretch gap-3 md:flex-row md:items-center md:justify-between md:gap-4',
                actions: 'mt-0 ps-7 md:ps-0 shrink-0',
            }"
            class="mb-6"
        >
            <template #actions>
                <div class="flex flex-wrap items-center gap-2">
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
            </template>
        </UAlert>

        <AdminTabbedCard
            :model-value="selectedFilter"
            :tabs="filterTabs"
            label="Filter changelog status"
            id-prefix="cl"
            class="flex-1"
            @update:model-value="loadChangelog($event)"
        >
            <template #controls>
                <span class="text-[13px]/5 text-neutral-500 @xl:pe-2 dark:text-neutral-400">
                    Pride Versioning · Markdown SSOT
                </span>
            </template>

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
            >
                <template #actions>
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

            <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <li
                    v-for="item in items"
                    :key="item.id"
                    class="flex flex-col justify-between gap-4 py-4 first:pt-0 last:pb-0 sm:flex-row sm:items-start"
                >
                    <div class="min-w-0 flex-1">
                        <div
                            class="flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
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
                            <code
                                class="font-id text-[12px]/4 font-medium text-neutral-900 dark:text-neutral-100"
                            >
                                {{ item.version }}
                            </code>
                            <span aria-hidden="true">·</span>
                            <span class="text-neutral-700 dark:text-neutral-300">
                                {{ formatCategories(item.categories) }}
                            </span>
                            <template v-if="item.publish_seq > 0">
                                <span aria-hidden="true">·</span>
                                <span class="font-id text-[12px]/4">
                                    seq #{{ item.publish_seq }}
                                </span>
                            </template>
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
                            class="mt-1.5 text-[16px]/6 font-semibold tracking-tight text-neutral-950 dark:text-white"
                        >
                            {{ item.title_ja }}
                        </h3>
                        <p
                            v-if="item.title_en"
                            class="mt-0.5 text-[13px]/5 text-neutral-600 dark:text-neutral-400"
                        >
                            {{ item.title_en }}
                        </p>

                        <p
                            class="mt-1.5 max-w-[65ch] line-clamp-2 text-[14px] leading-relaxed text-neutral-700 dark:text-neutral-300"
                        >
                            {{ leadPreview(item) }}
                        </p>

                        <div
                            class="mt-2 flex flex-wrap items-center gap-x-2 gap-y-1 text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            <span v-if="item.published_at">
                                Published {{ formatDateTime(item.published_at, timeZone) }}
                            </span>
                            <span v-if="item.published_at" aria-hidden="true">·</span>
                            <span>Updated {{ formatDateTime(item.updated_at, timeZone) }}</span>
                            <template v-if="item.announce_message_id">
                                <span aria-hidden="true">·</span>
                                <span>Discord posted</span>
                            </template>
                            <template v-if="item.github_release_url">
                                <span aria-hidden="true">·</span>
                                <a
                                    :href="item.github_release_url"
                                    target="_blank"
                                    rel="noopener noreferrer"
                                    class="text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                                >
                                    GitHub Release ↗
                                </a>
                            </template>
                            <template v-if="item.external_synced_at">
                                <span aria-hidden="true">·</span>
                                <span>
                                    Synced {{ formatDateTime(item.external_synced_at, timeZone) }}
                                </span>
                            </template>
                        </div>
                    </div>

                    <div class="flex shrink-0 flex-wrap items-center gap-2">
                        <UButton
                            :to="`/admin/changelog/${item.id}`"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-pencil-simple"
                            label="Edit"
                        />

                        <UButton
                            v-if="item.status === 'published'"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-arrows-clockwise"
                            label="Resync external"
                            :loading="resyncingIds.has(item.id)"
                            :disabled="updatingIds.has(item.id)"
                            @click="resyncExternal(item)"
                        />

                        <UButton
                            v-if="item.status !== 'published'"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-paper-plane-tilt"
                            label="Publish"
                            :loading="updatingIds.has(item.id)"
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
                            :disabled="resyncingIds.has(item.id)"
                            @click="setEntryStatus(item, 'archived')"
                        />

                        <template v-if="item.status !== 'published'">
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
                            <UButton
                                v-else
                                color="neutral"
                                variant="ghost"
                                size="sm"
                                square
                                icon="i-ph-trash"
                                aria-label="Delete entry"
                                class="touch-target"
                                :disabled="updatingIds.has(item.id)"
                                @click="confirmDeleteId = item.id"
                            />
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
