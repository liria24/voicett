<script setup lang="ts">
import { t } from "vite-hub/i18n";

import { OverlayClient } from "~/utils/overlay/client.client";
import type { OverlayViewState } from "~/utils/overlay/client.client";

const props = defineProps<{
    wsUrl: string;
}>();

const view = ref<OverlayViewState>({
    status: "idle",
    audibleLeader: false,
    autoplayBlocked: false,
    webcodecs: false,
    captionText: "",
    captionAuthor: "",
    creditLabel: "",
    activeSeq: 0,
});

let client: OverlayClient | null = null;

onMounted(() => {
    client = new OverlayClient(props.wsUrl, (next) => {
        view.value = next;
    });
    void client.start();
});

onBeforeUnmount(() => {
    client?.dispose();
    client = null;
});

async function handleUnlock(): Promise<void> {
    await client?.unlockAudio();
}

const statusNotice = computed<string | null>(() => {
    switch (view.value.status) {
        case "missing_token":
            return t`オーバーレイURLの末尾にセッショントークン（#...）が含まれていません。`;
        case "unauthorized":
            return t`オーバーレイURLが無効または再発行されています。設定画面からURLを再コピーしてください。`;
        case "too_many_connections":
            return t`このオーバーレイURLの同時接続数が上限に達しています。不要なブラウザソースを閉じて再読み込みしてください。`;
        case "session_closed":
            return t`この読み上げセッションは終了しました。`;
        case "missing_endpoint":
            return t`音声サーバーの接続先が設定されていません。`;
        default:
            return null;
    }
});
</script>

<template>
    <main
        class="relative flex min-h-dvh w-full flex-col justify-end bg-transparent p-6 font-sans text-white antialiased"
    >
        <div
            v-if="view.autoplayBlocked"
            class="fixed inset-0 z-20 flex items-center justify-center bg-black/65 p-4 backdrop-blur-xs"
        >
            <button
                type="button"
                class="cursor-pointer rounded-xl border border-white/25 bg-neutral-950/90 px-6 py-3.5 text-base font-medium text-white shadow-xl transition hover:bg-neutral-900 focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-white"
                @click="handleUnlock"
            >
                {{ t`クリックして音声を有効化` }}
            </button>
        </div>

        <div
            v-if="statusNotice"
            role="status"
            class="mx-auto max-w-xl rounded-xl border border-white/20 bg-neutral-950/85 px-4 py-3 text-sm leading-relaxed text-neutral-100 shadow-lg"
        >
            {{ statusNotice }}
        </div>

        <section
            v-if="view.captionText"
            aria-live="polite"
            class="mx-auto mb-3 w-full max-w-3xl rounded-2xl border border-white/15 bg-neutral-950/82 px-5 py-3.5 shadow-2xl backdrop-blur-xs"
        >
            <p
                v-if="view.captionAuthor"
                class="mb-1 text-xs font-medium tracking-wide text-neutral-300 wrap-anywhere"
            >
                {{ view.captionAuthor }}
            </p>
            <p class="text-xl font-medium leading-snug tracking-tight text-white wrap-anywhere">
                {{ view.captionText }}
            </p>
        </section>

        <div v-if="view.creditLabel" class="flex justify-end">
            <span
                class="rounded-full border border-white/15 bg-neutral-950/75 px-3 py-1 font-mono text-[11px] tracking-tight text-neutral-200"
            >
                {{ view.creditLabel }}
            </span>
        </div>
    </main>
</template>
