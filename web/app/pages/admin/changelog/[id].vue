<script setup lang="ts">
import type { RouteLocationRaw } from "vue-router";
import type {
    AdminChangelogItem,
    AdminChangelogListResponse,
    AdminChangelogMutationResponse,
    AdminChangelogResyncResponse,
} from "~~/shared/types/voicett";

import type { ChangelogEditorSubmitPayload } from "~/components/admin/changelog/EditorForm.vue";
import { adminClientCache } from "~/utils/admin-cache";

definePageMeta({
    auth: "user",
});

interface ChangelogNotice {
    text: string;
    url?: string;
    urlLabel?: string;
    tone?: "success" | "warning";
}

const route = useRoute();
const router = useRouter();
const reqFetch = useRequestFetch();
const { handleAuthFailure, handleFetchError } = useAdminAuth();
const flashNotice = useState<ChangelogNotice | null>("admin-changelog-notice", () => null);

const entryId = computed<number | null>(() => {
    const raw = Array.isArray(route.params.id) ? route.params.id[0] : route.params.id;
    if (typeof raw !== "string" || !/^[1-9]\d*$/.test(raw)) {
        return null;
    }
    const n = Number(raw);
    return Number.isSafeInteger(n) && n > 0 ? n : null;
});

function findCachedEntry(id: number | null): AdminChangelogItem | null {
    if (id === null) {
        return null;
    }
    for (const filter of ["all", "draft", "published", "archived"] as const) {
        const list = adminClientCache.getChangelog(filter);
        const hit = list?.items.find((item) => item.id === id);
        if (hit) {
            return hit;
        }
    }
    return null;
}

const loadError = ref<string | null>(null);

const { data: loadedEntry, pending: loadPending } = await useAsyncData<AdminChangelogItem | null>(
    () => `admin-changelog-entry-${entryId.value ?? "invalid"}`,
    async () => {
        const id = entryId.value;
        if (id === null) {
            return null;
        }
        const cached = findCachedEntry(id);
        if (cached) {
            return cached;
        }
        try {
            const list = await reqFetch<AdminChangelogListResponse>("/api/admin/changelog", {
                query: { status: "all", limit: 200 },
            });
            adminClientCache.setChangelog("all", list);
            return list.items.find((item) => item.id === id) ?? null;
        } catch (err: unknown) {
            if (!handleFetchError(err) && import.meta.client) {
                loadError.value = "Failed to load changelog entry.";
            }
            return null;
        }
    },
    { lazy: true },
);

const entry = computed<AdminChangelogItem | null>(
    () => loadedEntry.value ?? findCachedEntry(entryId.value),
);

useHead({
    title: computed(() =>
        entry.value ? `Edit ${entry.value.version} - voicett` : "Edit changelog entry - voicett",
    ),
});

const formRef = ref<{
    submitStatus: (status: "draft" | "published" | "archived") => void;
    markSaved: () => void;
} | null>(null);

const submitting = ref(false);
const deleting = ref(false);
const resyncing = ref(false);
const errorMessage = ref<string | null>(null);
const resyncNotice = ref<ChangelogNotice | null>(null);
const isDirty = ref(false);
const leaveModalOpen = ref(false);
const pendingDestination = ref<RouteLocationRaw | null>(null);
let bypassLeaveGuard = false;

function onBeforeUnload(event: BeforeUnloadEvent): void {
    if (!isDirty.value || bypassLeaveGuard) {
        return;
    }
    event.preventDefault();
}

onMounted(() => {
    window.addEventListener("beforeunload", onBeforeUnload);
});

onBeforeUnmount(() => {
    window.removeEventListener("beforeunload", onBeforeUnload);
});

onBeforeRouteLeave((to) => {
    if (!isDirty.value || bypassLeaveGuard) {
        return true;
    }
    pendingDestination.value = to.fullPath;
    leaveModalOpen.value = true;
    return false;
});

function confirmLeave(): void {
    const dest = pendingDestination.value;
    leaveModalOpen.value = false;
    pendingDestination.value = null;
    if (!dest) {
        return;
    }
    bypassLeaveGuard = true;
    void router.push(dest);
}

async function handleSubmit(payload: ChangelogEditorSubmitPayload): Promise<void> {
    if (submitting.value || deleting.value || resyncing.value) {
        return;
    }
    submitting.value = true;
    errorMessage.value = null;
    resyncNotice.value = null;
    try {
        const res = await fetch("/api/admin/changelog", {
            method: "PATCH",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(payload),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            const errBody = (await res.json().catch(() => null)) as { message?: string } | null;
            errorMessage.value = errBody?.message ?? "Failed to save changelog entry.";
            return;
        }
        const saved = (await res.json()) as AdminChangelogMutationResponse;
        adminClientCache.clearChangelog();
        formRef.value?.markSaved();
        isDirty.value = false;
        bypassLeaveGuard = true;
        const warnings = [
            saved.discord_warning ? `Discord: ${saved.discord_warning}` : "",
            saved.github_warning ? `GitHub: ${saved.github_warning}` : "",
        ]
            .filter(Boolean)
            .join(" ");
        flashNotice.value =
            saved.item.status === "published"
                ? {
                      text: warnings
                          ? `Saved published ${saved.item.version} with external sync notice: ${warnings}`
                          : `Saved published ${saved.item.version} and refreshed public /changelog & Atom caches.`,
                      url: `/changelog#${saved.item.version}`,
                      urlLabel: "Open /changelog",
                      tone: warnings ? "warning" : "success",
                  }
                : {
                      text: `Saved changes to ${saved.item.version}.`,
                      tone: "success",
                  };
        await router.push("/admin/changelog");
    } catch {
        errorMessage.value = "Failed to save changelog entry. Check your connection.";
    } finally {
        submitting.value = false;
    }
}

async function handleResyncExternal(): Promise<void> {
    const current = entry.value;
    if (
        !current ||
        current.status !== "published" ||
        resyncing.value ||
        submitting.value ||
        deleting.value
    ) {
        return;
    }
    if (isDirty.value) {
        errorMessage.value = "Save your edits first before resyncing Discord and GitHub.";
        return;
    }
    resyncing.value = true;
    errorMessage.value = null;
    resyncNotice.value = null;
    try {
        const res = await fetch("/api/admin/changelog/resync", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ id: current.id }),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            const errBody = (await res.json().catch(() => null)) as { message?: string } | null;
            errorMessage.value = errBody?.message ?? "Failed to resync changelog entry externally.";
            return;
        }
        const result = (await res.json()) as AdminChangelogResyncResponse;
        loadedEntry.value = result.item;
        adminClientCache.clearChangelog();
        const warnings = [
            result.discord_warning ? `Discord: ${result.discord_warning}` : "",
            result.github_warning ? `GitHub: ${result.github_warning}` : "",
        ]
            .filter(Boolean)
            .join(" ");
        resyncNotice.value = {
            text: warnings
                ? `Resynced ${result.item.version} with warnings: ${warnings}`
                : `Resynced ${result.item.version} to Discord #announcements, GitHub Release, and Web caches.`,
            url: result.item.github_release_url || `/changelog#${result.item.version}`,
            urlLabel: result.item.github_release_url ? "Open GitHub Release" : "Open /changelog",
            tone: warnings ? "warning" : "success",
        };
    } catch {
        errorMessage.value = "Failed to resync changelog entry externally.";
    } finally {
        resyncing.value = false;
    }
}

async function handleDelete(target: AdminChangelogItem): Promise<void> {
    if (deleting.value || submitting.value || resyncing.value) {
        return;
    }
    if (target.status === "published") {
        errorMessage.value = "Archive a published entry before deleting it.";
        return;
    }
    deleting.value = true;
    errorMessage.value = null;
    try {
        const res = await fetch("/api/admin/changelog", {
            method: "DELETE",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ id: target.id }),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            const errBody = (await res.json().catch(() => null)) as { message?: string } | null;
            errorMessage.value = errBody?.message ?? "Failed to delete changelog entry.";
            return;
        }
        adminClientCache.clearChangelog();
        isDirty.value = false;
        bypassLeaveGuard = true;
        flashNotice.value = { text: `Deleted ${target.version}.`, tone: "success" };
        await router.push("/admin/changelog");
    } catch {
        errorMessage.value = "Failed to delete changelog entry.";
    } finally {
        deleting.value = false;
    }
}
</script>

<template>
    <AdminPanel
        id="changelog-edit"
        :title="entry ? entry.version : 'Edit entry'"
        :loading="loadPending || submitting || deleting || resyncing"
        :hide-refresh="true"
    >
        <template #title-prefix>
            <UButton
                to="/admin/changelog"
                color="neutral"
                variant="outline"
                size="sm"
                icon="i-ph-arrow-left"
                label="Changelog"
            />
        </template>

        <template v-if="entry" #controls>
            <UButton
                v-if="entry.status === 'published'"
                color="neutral"
                variant="outline"
                size="sm"
                icon="i-ph-arrows-clockwise"
                label="Resync external"
                :loading="resyncing"
                :disabled="submitting || deleting"
                @click="handleResyncExternal"
            />
            <UButton
                v-if="entry.status !== 'published'"
                color="neutral"
                variant="outline"
                size="sm"
                label="Save changes"
                :loading="submitting"
                :disabled="deleting || resyncing"
                @click="formRef?.submitStatus(entry.status === 'archived' ? 'archived' : 'draft')"
            />
            <UButton
                color="primary"
                variant="solid"
                size="sm"
                :label="entry.status === 'published' ? 'Save published' : 'Save & publish'"
                :loading="submitting"
                :disabled="deleting || resyncing"
                @click="formRef?.submitStatus('published')"
            />
        </template>

        <UAlert
            v-if="loadError"
            color="error"
            variant="subtle"
            icon="i-ph-warning-circle"
            :description="loadError"
            class="mb-6"
        />

        <UAlert
            v-if="resyncNotice"
            :color="resyncNotice.tone === 'warning' ? 'warning' : 'success'"
            variant="subtle"
            :icon="resyncNotice.tone === 'warning' ? 'i-ph-warning' : 'i-ph-check-circle'"
            :description="resyncNotice.text"
            :ui="{
                root: 'flex-col items-stretch gap-3 md:flex-row md:items-center md:justify-between md:gap-4',
                actions: 'mt-0 ps-7 md:ps-0 shrink-0',
            }"
            class="mb-6"
        >
            <template v-if="resyncNotice.url" #actions>
                <UButton
                    :to="resyncNotice.url"
                    target="_blank"
                    external
                    color="neutral"
                    variant="outline"
                    size="xs"
                    trailing-icon="i-ph-arrow-up-right"
                    :label="resyncNotice.urlLabel ?? 'Open'"
                />
            </template>
        </UAlert>

        <div v-if="loadPending && !entry" class="space-y-4" aria-hidden="true">
            <USkeleton class="h-36 w-full rounded-xl" />
            <USkeleton class="h-72 w-full rounded-xl" />
        </div>

        <AdminCard v-else-if="!entry" class="flex flex-1 flex-col">
            <AdminEmptyState
                figure="drawer"
                figure-label="Changelog entry not found"
                description="This changelog entry could not be found."
                padding-class="py-12"
            >
                <template #actions>
                    <UButton
                        to="/admin/changelog"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        icon="i-ph-arrow-left"
                        label="Back to Changelog"
                    />
                </template>
            </AdminEmptyState>
        </AdminCard>

        <AdminChangelogEditorForm
            v-else
            ref="formRef"
            :entry="entry"
            :submitting="submitting"
            :deleting="deleting"
            :error-message="errorMessage"
            @submit="handleSubmit"
            @delete="handleDelete"
            @update:dirty="isDirty = $event"
        />

        <UModal
            v-model:open="leaveModalOpen"
            title="Discard unsaved changes?"
            description="You have unsaved edits to this changelog entry. Leaving now will discard them."
            :ui="{ content: 'max-w-md' }"
        >
            <template #footer>
                <div class="flex w-full justify-end gap-2">
                    <UButton
                        color="neutral"
                        variant="outline"
                        size="sm"
                        label="Keep editing"
                        @click="leaveModalOpen = false"
                    />
                    <UButton
                        color="error"
                        variant="solid"
                        size="sm"
                        label="Discard changes"
                        @click="confirmLeave"
                    />
                </div>
            </template>
        </UModal>
    </AdminPanel>
</template>
