<script setup lang="ts">
import type { AdminChangelogGenerateResponse } from "~~/shared/types/voicett";
import { normalizeChangelogVersion } from "~~/shared/utils/changelog-text";

import { readAdminResponseError } from "~/utils/admin-resources";

export interface SuggestedPrideVersions {
    initial: boolean;
    patch: string;
    minor: string;
    major: string;
}

const props = defineProps<{
    open: boolean;
    suggestedVersions: SuggestedPrideVersions;
    prefillVersion?: string;
}>();

const emit = defineEmits<{
    "update:open": [value: boolean];
    dispatched: [response: AdminChangelogGenerateResponse];
}>();

const { handleAuthFailure } = useAdminAuth();

const version = ref("v1.0.0");
const fromRef = ref("");
const notes = ref("");
const generating = ref(false);
const errorMessage = ref<string | null>(null);

watch(
    () => props.open,
    (isOpen) => {
        if (isOpen) {
            errorMessage.value = null;
            version.value = props.prefillVersion ?? props.suggestedVersions.patch;
            fromRef.value = "";
            notes.value = "";
        }
    },
);

async function handleSubmit(): Promise<void> {
    if (generating.value) {
        return;
    }
    errorMessage.value = null;
    const normalized = normalizeChangelogVersion(version.value);
    if (!normalized) {
        errorMessage.value = "Version must follow Pride Versioning (e.g. v1.0.0).";
        return;
    }
    generating.value = true;
    try {
        const res = await fetch("/api/admin/changelog/generate", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({
                version: normalized,
                ...(fromRef.value.trim() ? { from_ref: fromRef.value.trim() } : {}),
                ...(notes.value.trim() ? { notes: notes.value.trim() } : {}),
            }),
        });
        if (handleAuthFailure(res)) {
            return;
        }
        if (!res.ok) {
            errorMessage.value = await readAdminResponseError(
                res,
                "Unable to start GitHub Actions draft workflow.",
            );
            return;
        }
        const dispatched = (await res.json()) as AdminChangelogGenerateResponse;
        emit("update:open", false);
        emit("dispatched", dispatched);
    } catch {
        errorMessage.value = "Unable to start draft workflow. Check your connection.";
    } finally {
        generating.value = false;
    }
}
</script>

<template>
    <UModal
        :open="open"
        title="Generate changelog draft"
        description="Dispatches the GitHub Actions workflow using Gemini to draft bilingual release notes from commits and PRs since the previous tag."
        :ui="{ content: 'max-w-lg' }"
        @update:open="emit('update:open', $event)"
    >
        <template #body>
            <form id="generate-changelog-form" class="space-y-4" @submit.prevent="handleSubmit">
                <UAlert
                    v-if="errorMessage"
                    color="error"
                    variant="subtle"
                    icon="i-ph-warning-circle"
                    :description="errorMessage"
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
                                @click="version = suggestedVersions.patch"
                            >
                                Patch ({{ suggestedVersions.patch }})
                            </button>
                            <button
                                type="button"
                                class="font-id cursor-pointer text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                                @click="version = suggestedVersions.minor"
                            >
                                Minor ({{ suggestedVersions.minor }})
                            </button>
                            <button
                                type="button"
                                class="font-id cursor-pointer text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                                @click="version = suggestedVersions.major"
                            >
                                Major ({{ suggestedVersions.major }})
                            </button>
                        </div>
                    </div>
                    <UInput
                        id="gen-version"
                        v-model="version"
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
                        v-model="fromRef"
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
                        v-model="notes"
                        :rows="3"
                        placeholder="Highlight specific changes or tone notes for the draft..."
                        class="w-full"
                        size="sm"
                    />
                </div>

                <p class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    If Gemini is unavailable, the workflow fails cleanly without saving a fallback
                    draft and sends an alert to your official review channel.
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
                    @click="emit('update:open', false)"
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
</template>
