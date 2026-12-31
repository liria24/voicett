<script setup lang="ts">
import type { AdminChangelogMutationResponse } from "~~/shared/types/voicett";
import type { ChangelogTemplatePayload } from "~~/shared/utils/changelog-templates";

import type { ChangelogEditorSubmitPayload } from "~/components/admin/changelog/EditorForm.vue";
import { adminClientCache } from "~/utils/admin-cache";
import { ADMIN_ENDPOINTS, readAdminResponseError } from "~/utils/admin-resources";
import { buildChangelogPublishedNotice, useChangelogFlashNotice } from "~/utils/changelog-notice";

definePageMeta({
    auth: "user",
});

useHead({
    title: "New changelog entry - voicett",
});

const { handleAuthFailure } = useAdminAuth();
const flashNotice = useChangelogFlashNotice();

const formRef = ref<{
    submitStatus: (status: "draft" | "published" | "archived") => void;
    applyTemplate: (payload: ChangelogTemplatePayload) => void;
    markSaved: () => void;
    clearSavedDraft: () => void;
} | null>(null);

const submitting = ref(false);
const errorMessage = ref<string | null>(null);
const isDirty = ref(false);
const hasEditorContent = ref(false);
const templateModalOpen = ref(false);
const { leaveModalOpen, navigateWithoutGuard, confirmLeave } = useUnsavedLeaveGuard(isDirty);

const latestVersion = computed<string | null>(() => {
    const cached = adminClientCache.getChangelog("all")?.items ?? [];
    for (const item of cached) {
        if (item.status === "published" && item.version) {
            return item.version;
        }
    }
    return cached[0]?.version ?? null;
});

function handleApplyTemplate(payload: ChangelogTemplatePayload): void {
    formRef.value?.applyTemplate(payload);
}

async function handleSubmit(payload: ChangelogEditorSubmitPayload): Promise<void> {
    if (submitting.value) {
        return;
    }
    submitting.value = true;
    errorMessage.value = null;
    try {
        const res = await fetch(ADMIN_ENDPOINTS.changelogBase, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(payload),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            errorMessage.value = await readAdminResponseError(
                res,
                "Failed to save changelog entry.",
            );
            return;
        }
        const saved = (await res.json()) as AdminChangelogMutationResponse;
        adminClientCache.clearChangelog();
        formRef.value?.markSaved();
        isDirty.value = false;
        flashNotice.value =
            saved.item.status === "published"
                ? buildChangelogPublishedNotice(saved.item.version, saved, "publish")
                : {
                      text: `Created draft ${saved.item.version}.`,
                      tone: "success",
                  };
        await navigateWithoutGuard("/admin/changelog");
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
                icon="i-ph-file-text"
                label="Use template"
                :disabled="submitting"
                @click="templateModalOpen = true"
            />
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
            :latest-version="latestVersion"
            :submitting="submitting"
            :error-message="errorMessage"
            :enable-draft-persistence="true"
            @submit="handleSubmit"
            @update:dirty="isDirty = $event"
            @update:has-content="hasEditorContent = $event"
        />

        <AdminChangelogTemplateModal
            v-model:open="templateModalOpen"
            :has-existing-content="hasEditorContent"
            @apply="handleApplyTemplate"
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
