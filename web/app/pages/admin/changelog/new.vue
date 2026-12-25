<script setup lang="ts">
import type { RouteLocationRaw } from "vue-router";
import type { AdminChangelogMutationResponse } from "~~/shared/types/voicett";

import type { ChangelogEditorSubmitPayload } from "~/components/admin/changelog/EditorForm.vue";
import { adminClientCache } from "~/utils/admin-cache";

definePageMeta({
    auth: "user",
});

useHead({
    title: "New changelog entry - voicett",
});

const router = useRouter();
const { handleAuthFailure } = useAdminAuth();
const flashNotice = useState<{ text: string; url?: string } | null>(
    "admin-changelog-notice",
    () => null,
);

const formRef = ref<{
    submitStatus: (status: "draft" | "published" | "archived") => void;
    markSaved: () => void;
    clearSavedDraft: () => void;
} | null>(null);

const submitting = ref(false);
const errorMessage = ref<string | null>(null);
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
    if (submitting.value) {
        return;
    }
    submitting.value = true;
    errorMessage.value = null;
    try {
        const res = await fetch("/api/admin/changelog", {
            method: "POST",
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
        flashNotice.value =
            saved.item.status === "published"
                ? {
                      text: `Published "${saved.item.slug}" and refreshed public /changelog caches.`,
                      url: `/changelog#entry-${saved.item.slug}`,
                  }
                : {
                      text: `Created draft "${saved.item.slug}".`,
                  };
        await router.push("/admin/changelog");
    } catch {
        errorMessage.value = "Failed to save changelog entry. Check your connection.";
    } finally {
        submitting.value = false;
    }
}
</script>

<template>
    <AdminPanel id="changelog-new" title="New entry" :loading="submitting" :hide-refresh="true">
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

        <template #controls>
            <UButton
                color="neutral"
                variant="outline"
                size="sm"
                label="Save draft"
                :loading="submitting"
                @click="formRef?.submitStatus('draft')"
            />
            <UButton
                color="primary"
                variant="solid"
                size="sm"
                label="Save & publish"
                :loading="submitting"
                @click="formRef?.submitStatus('published')"
            />
        </template>

        <AdminChangelogEditorForm
            ref="formRef"
            :submitting="submitting"
            :error-message="errorMessage"
            :enable-draft-persistence="true"
            @submit="handleSubmit"
            @update:dirty="isDirty = $event"
        />

        <UModal
            v-model:open="leaveModalOpen"
            title="Leave with unsaved changes?"
            description="Your draft is saved locally in this browser, so you can return later or leave now."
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
                        color="primary"
                        variant="solid"
                        size="sm"
                        label="Leave page"
                        @click="confirmLeave"
                    />
                </div>
            </template>
        </UModal>
    </AdminPanel>
</template>
