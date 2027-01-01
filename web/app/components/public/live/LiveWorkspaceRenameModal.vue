<script setup lang="ts">
import { t } from "vite-hub/i18n";

const props = defineProps<{
    open: boolean;
    currentName: string;
    busy: boolean;
    errorMessage?: string | null;
}>();

const emit = defineEmits<{
    "update:open": [value: boolean];
    save: [name: string];
}>();

const draftName = ref("");

watch(
    () => props.open,
    (isOpen) => {
        if (isOpen) {
            draftName.value = props.currentName;
        }
    },
    { immediate: true },
);

function handleOpenUpdate(next: boolean): void {
    if (props.busy && !next) {
        return;
    }
    emit("update:open", next);
}

function handleSubmit(): void {
    if (props.busy) {
        return;
    }
    emit("save", draftName.value.trim());
}

const modalUi = {
    overlay: "bg-black/60 dark:bg-black/60 backdrop-blur-none",
    content:
        "voicett-public rounded-none border border-(--pub-rule-strong) bg-(--pub-canvas) dark:bg-(--pub-canvas) text-(--pub-ink) shadow-none ring-0 dark:ring-0 divide-(--pub-rule) dark:divide-(--pub-rule) sm:max-w-md",
    header: "px-6 sm:px-6 py-4 min-h-0",
    title: "text-[16px] font-semibold tracking-[-0.02em] text-(--pub-ink) dark:text-(--pub-ink)",
    body: "p-6 sm:p-6",
    footer: "px-6 sm:px-6 py-4 justify-end gap-2.5",
};
</script>

<template>
    <UModal
        :open="open"
        :title="t`ワークスペース名を編集`"
        :ui="modalUi"
        @update:open="handleOpenUpdate"
    >
        <template #body>
            <form id="live-rename-workspace-form" class="space-y-4" @submit.prevent="handleSubmit">
                <div
                    v-if="errorMessage"
                    role="alert"
                    class="border border-(--pub-err) px-3.5 py-2.5 text-[13px] leading-[1.6] text-(--pub-err-text)"
                >
                    {{ errorMessage }}
                </div>

                <div>
                    <label
                        for="live-rename-ws-input"
                        class="block text-[13px] text-(--pub-ink-muted)"
                    >
                        {{ t`ワークスペース名` }}
                    </label>
                    <input
                        id="live-rename-ws-input"
                        v-model="draftName"
                        type="text"
                        maxlength="64"
                        autocomplete="off"
                        :disabled="busy"
                        class="mt-1.5 h-10 w-full border border-(--pub-rule) bg-transparent px-3 text-[14px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:opacity-60"
                    />
                </div>
            </form>
        </template>

        <template #footer>
            <button
                type="button"
                :disabled="busy"
                class="h-9 cursor-pointer border border-(--pub-rule) px-4 text-[13px] text-(--pub-ink-muted) transition-colors duration-150 hover:border-(--pub-rule-strong) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                @click="handleOpenUpdate(false)"
            >
                {{ t`キャンセル` }}
            </button>
            <button
                type="submit"
                form="live-rename-workspace-form"
                :disabled="busy"
                class="h-9 cursor-pointer border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-4 text-[13px] font-medium text-(--pub-cta-ink) transition-colors duration-150 hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
            >
                {{ busy ? t`保存中…` : t`保存` }}
            </button>
        </template>
    </UModal>
</template>
