<script setup lang="ts">
import { t } from "vite-hub/i18n";
import { LEGAL_CONSENT_NOTICE } from "~~/shared/content/legal";

const props = defineProps<{
    open: boolean;
    locale: string;
    busy: boolean;
    errorMessage: string | null;
}>();

const emit = defineEmits<{
    accept: [version: string];
    signOut: [];
}>();

const dialogRef = ref<HTMLDialogElement | null>(null);
const cancelHintVisible = ref(false);

const isEnglish = computed(() => props.locale.toLowerCase().startsWith("en"));
const effectiveDate = computed(() =>
    isEnglish.value ? LEGAL_CONSENT_NOTICE.effectiveDateEn : LEGAL_CONSENT_NOTICE.effectiveDateJa,
);

function syncDialogOpen(shouldOpen: boolean): void {
    if (!import.meta.client) {
        return;
    }
    const el = dialogRef.value;
    if (!el) {
        return;
    }
    if (shouldOpen) {
        if (!el.open && typeof el.showModal === "function") {
            el.showModal();
        }
    } else if (el.open) {
        el.close();
        cancelHintVisible.value = false;
    }
}

watch(
    () => props.open,
    (shouldOpen) => {
        syncDialogOpen(shouldOpen);
    },
    { flush: "post" },
);

onMounted(() => {
    syncDialogOpen(props.open);
});

onBeforeUnmount(() => {
    if (dialogRef.value?.open) {
        dialogRef.value.close();
    }
});

function handleCancelAttempt(): void {
    cancelHintVisible.value = true;
}

function handleAccept(): void {
    if (props.busy) {
        return;
    }
    cancelHintVisible.value = false;
    emit("accept", LEGAL_CONSENT_NOTICE.version);
}
</script>

<template>
    <dialog
        ref="dialogRef"
        closedby="none"
        aria-labelledby="live-reconsent-title"
        class="voicett-reconsent-dialog m-auto w-[calc(100%-2rem)] max-w-130 border border-(--pub-rule-strong) bg-(--pub-canvas) p-0 text-(--pub-ink)"
        @cancel.prevent="handleCancelAttempt"
    >
        <div class="p-5 sm:p-6">
            <p class="text-[12px] tracking-[0.03em] text-(--pub-ink-muted)">
                {{ t`重要なお知らせ` }} · {{ effectiveDate }}
            </p>

            <h2
                id="live-reconsent-title"
                tabindex="-1"
                autofocus
                class="mt-1.5 text-[18px] font-medium leading-[1.35] tracking-[-0.02em] text-(--pub-ink) focus:outline-none"
            >
                {{ t`利用規約・プライバシーポリシー改定のご確認` }}
            </h2>

            <p class="mt-3 text-[13px] leading-[1.75] text-(--pub-ink-muted)">
                {{
                    t`利用規約およびプライバシーポリシーに重要な改定を行いました。配信コメント読み上げの設定を引き続きご利用いただくには、最新の利用規約およびプライバシーポリシーをご確認のうえ同意してください。`
                }}
            </p>

            <div class="mt-4 flex flex-wrap items-center gap-x-5 gap-y-2 text-[13px]">
                <a
                    href="/terms"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex items-center gap-1 border-b border-(--pub-rule-strong) pb-px text-(--pub-ink) transition-opacity hover:opacity-80 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                >
                    <span>{{ t`利用規約を読む` }}</span>
                    <span aria-hidden="true">↗</span>
                </a>
                <a
                    href="/privacy"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex items-center gap-1 border-b border-(--pub-rule-strong) pb-px text-(--pub-ink) transition-opacity hover:opacity-80 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                >
                    <span>{{ t`プライバシーポリシーを読む` }}</span>
                    <span aria-hidden="true">↗</span>
                </a>
            </div>

            <div
                v-if="errorMessage"
                role="alert"
                class="mt-4 border border-(--pub-err) px-3.5 py-2.5 text-[12px] leading-[1.6] text-(--pub-err-text)"
            >
                {{ errorMessage }}
            </div>

            <p
                v-if="cancelHintVisible"
                id="live-reconsent-cancel-hint"
                role="status"
                class="mt-4 border-s-2 border-(--pub-warn) ps-3 text-[12px] leading-[1.65] text-(--pub-ink-muted)"
            >
                {{
                    t`設定の編集を続けるには改定内容への同意が必要です。同意されない場合は下の「ログアウト」をお選びください。`
                }}
            </p>

            <div class="mt-6 flex flex-col gap-3">
                <button
                    type="button"
                    :disabled="busy"
                    :aria-describedby="cancelHintVisible ? 'live-reconsent-cancel-hint' : undefined"
                    class="inline-flex min-h-11 w-full cursor-pointer items-center justify-center border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-4 py-2.5 text-[13px] font-medium text-(--pub-cta-ink) transition-colors hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                    @click="handleAccept"
                >
                    {{ busy ? t`同意を記録中…` : t`改定内容に同意して利用を続ける` }}
                </button>

                <div
                    class="flex items-center justify-end border-t border-(--pub-rule) pt-3 text-[12px] text-(--pub-ink-muted)"
                >
                    <button
                        type="button"
                        :disabled="busy"
                        class="cursor-pointer border-b border-(--pub-rule-strong) pb-px text-(--pub-ink) transition-opacity hover:opacity-80 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                        @click="emit('signOut')"
                    >
                        {{ t`ログアウト` }}
                    </button>
                </div>
            </div>
        </div>
    </dialog>
</template>

<style scoped>
dialog.voicett-reconsent-dialog:modal {
    overscroll-behavior: contain;
}

dialog.voicett-reconsent-dialog::backdrop {
    overflow: hidden;
    overscroll-behavior: contain;
    background-color: rgb(0 0 0 / 0.55);
}
</style>
