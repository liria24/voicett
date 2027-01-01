<script setup lang="ts">
import { t } from "vite-hub/i18n";
import {
    creditAttributionForLiveVoiceKey,
    decodeLiveVoiceKey,
    DEFAULT_LIVE_VOICE_KEY,
} from "~~/shared/constants/live-voices";
import type { LiveProvider } from "~~/shared/types/live";

const YOUTUBE_CHANNEL_ID_RE = /^UC[A-Za-z0-9_-]{20,30}$/;

const props = defineProps<{
    open: boolean;
    linkedTwitch: boolean;
    busy: boolean;
    signOutBusy?: boolean;
    errorMessage: string | null;
}>();

const emit = defineEmits<{
    submit: [
        payload: {
            name: string;
            default_provider: LiveProvider;
            default_voice_id: string;
            default_style_id: number;
            speed_scale: number;
            volume_percent: number;
            youtube_channel_id?: string;
        },
    ];
    signOut: [];
}>();

const voiceGroups = useLiveVoiceGroups();

const workspaceName = ref(t`配信ワークスペース 1`);
const youtubeChannelId = ref("");
const youtubeError = ref<string | null>(null);
const selectedVoiceKey = ref(DEFAULT_LIVE_VOICE_KEY);
const speedScale = ref(1.15);
const volumePercent = ref(100);

watch(
    () => props.open,
    (isOpen) => {
        if (isOpen) {
            if (!workspaceName.value.trim()) {
                workspaceName.value = t`配信ワークスペース 1`;
            }
            youtubeError.value = null;
        }
    },
);

const creditAttribution = computed(() => creditAttributionForLiveVoiceKey(selectedVoiceKey.value));

function validateYoutubeInput(): boolean {
    if (props.linkedTwitch) {
        youtubeError.value = null;
        return true;
    }
    const raw = youtubeChannelId.value.trim();
    if (!raw) {
        youtubeError.value = null;
        return true;
    }
    if (!YOUTUBE_CHANNEL_ID_RE.test(raw)) {
        youtubeError.value = t`UC で始まる YouTube チャンネル ID を入力してください（空欄のまま進むこともできます）。`;
        return false;
    }
    youtubeError.value = null;
    return true;
}

function handleSubmit(): void {
    if (props.busy) {
        return;
    }
    if (!validateYoutubeInput()) {
        return;
    }
    const decoded = decodeLiveVoiceKey(selectedVoiceKey.value);
    const trimmedYt = props.linkedTwitch ? "" : youtubeChannelId.value.trim();

    emit("submit", {
        name: workspaceName.value.trim() || t`配信ワークスペース 1`,
        default_provider: decoded.default_provider,
        default_voice_id: decoded.default_voice_id,
        default_style_id: decoded.default_style_id,
        speed_scale: Math.min(2, Math.max(0.5, Number(speedScale.value) || 1.15)),
        volume_percent: Math.min(200, Math.max(10, Math.trunc(Number(volumePercent.value) || 100))),
        ...(trimmedYt ? { youtube_channel_id: trimmedYt } : {}),
    });
}

const modalUi = {
    overlay: "bg-black/60 dark:bg-black/60 backdrop-blur-none",
    content:
        "voicett-public rounded-none border border-(--pub-rule-strong) bg-(--pub-canvas) dark:bg-(--pub-canvas) text-(--pub-ink) shadow-none ring-0 dark:ring-0 divide-(--pub-rule) dark:divide-(--pub-rule) sm:max-w-lg",
    header: "px-6 sm:px-6 py-4 min-h-0",
    title: "text-[16px] font-semibold tracking-[-0.02em] text-(--pub-ink) dark:text-(--pub-ink)",
    body: "p-6 sm:p-6",
    footer: "px-6 sm:px-6 py-4 justify-between",
};
</script>

<template>
    <UModal :open="open" :dismissible="false" :close="false" :title="t`初期設定`" :ui="modalUi">
        <template #body>
            <form
                id="live-onboarding-form"
                class="space-y-5"
                novalidate
                @submit.prevent="handleSubmit"
            >
                <div
                    v-if="errorMessage"
                    role="alert"
                    class="border border-(--pub-err) px-3.5 py-2.5 text-[13px] leading-[1.6] text-(--pub-err-text)"
                >
                    {{ errorMessage }}
                </div>

                <div>
                    <label for="live-ob-ws-name" class="block text-[13px] text-(--pub-ink-muted)">
                        {{ t`ワークスペース名` }}
                    </label>
                    <input
                        id="live-ob-ws-name"
                        v-model="workspaceName"
                        type="text"
                        maxlength="64"
                        autocomplete="off"
                        :disabled="busy"
                        class="mt-1.5 h-10 w-full border border-(--pub-rule) bg-transparent px-3 text-[14px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:opacity-60"
                    />
                </div>

                <div v-if="!linkedTwitch">
                    <label
                        for="live-ob-yt-channel"
                        class="block text-[13px] text-(--pub-ink-muted)"
                    >
                        {{ t`YouTube チャンネル ID` }}
                    </label>
                    <input
                        id="live-ob-yt-channel"
                        v-model="youtubeChannelId"
                        type="text"
                        maxlength="128"
                        autocorrect="off"
                        autocapitalize="none"
                        spellcheck="false"
                        autocomplete="off"
                        placeholder="UC..."
                        :disabled="busy"
                        :aria-invalid="youtubeError ? 'true' : undefined"
                        :aria-describedby="youtubeError ? 'live-ob-yt-error' : undefined"
                        class="mt-1.5 h-10 w-full border border-(--pub-rule) bg-transparent px-3 text-[14px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:opacity-60"
                        @blur="validateYoutubeInput"
                    />
                    <p
                        v-if="youtubeError"
                        id="live-ob-yt-error"
                        role="alert"
                        class="mt-1.5 text-[13px] text-(--pub-err-text)"
                    >
                        {{ youtubeError }}
                    </p>
                </div>

                <div>
                    <label
                        for="live-ob-voice-preset"
                        class="block text-[13px] text-(--pub-ink-muted)"
                    >
                        {{ t`話者プリセット` }}
                    </label>
                    <select
                        id="live-ob-voice-preset"
                        v-model="selectedVoiceKey"
                        :disabled="busy"
                        class="mt-1.5 h-10 w-full border border-(--pub-rule) bg-(--pub-canvas) px-3 text-[14px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:opacity-60"
                    >
                        <optgroup
                            v-for="group in voiceGroups"
                            :key="group.provider"
                            :label="group.label"
                        >
                            <option v-for="opt in group.options" :key="opt.key" :value="opt.key">
                                {{ opt.label }}
                            </option>
                        </optgroup>
                    </select>
                    <p v-if="creditAttribution" class="mt-1.5 text-[13px] text-(--pub-ink-muted)">
                        {{ t`概要欄クレジット：`
                        }}<code class="text-(--pub-ink)">{{ creditAttribution }}</code>
                    </p>
                </div>

                <div class="grid gap-5 sm:grid-cols-2">
                    <div>
                        <label for="live-ob-speed" class="block text-[13px] text-(--pub-ink-muted)">
                            {{ t`話速` }} (<span class="tabular-nums text-(--pub-ink)">{{
                                speedScale.toFixed(2)
                            }}</span>x)
                        </label>
                        <input
                            id="live-ob-speed"
                            v-model.number="speedScale"
                            type="range"
                            min="0.5"
                            max="2.0"
                            step="0.05"
                            :disabled="busy"
                            class="mt-3 w-full accent-(--pub-ink)"
                        />
                    </div>
                    <div>
                        <label
                            for="live-ob-volume"
                            class="block text-[13px] text-(--pub-ink-muted)"
                        >
                            {{ t`音量` }} (<span class="tabular-nums text-(--pub-ink)">{{
                                volumePercent
                            }}</span>%)
                        </label>
                        <input
                            id="live-ob-volume"
                            v-model.number="volumePercent"
                            type="range"
                            min="10"
                            max="200"
                            step="5"
                            :disabled="busy"
                            class="mt-3 w-full accent-(--pub-ink)"
                        />
                    </div>
                </div>
            </form>
        </template>

        <template #footer>
            <button
                type="button"
                :disabled="busy || signOutBusy"
                class="cursor-pointer text-[13px] text-(--pub-ink-muted) underline underline-offset-4 transition-opacity duration-150 hover:opacity-80 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                @click="emit('signOut')"
            >
                {{ t`ログアウト` }}
            </button>

            <button
                type="submit"
                form="live-onboarding-form"
                :disabled="busy"
                class="inline-flex h-10 cursor-pointer items-center gap-2 border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-5 text-[14px] font-medium text-(--pub-cta-ink) transition-colors duration-150 hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
            >
                <span>{{ busy ? t`作成中…` : t`作成する` }}</span>
                <span v-if="!busy" aria-hidden="true">→</span>
            </button>
        </template>
    </UModal>
</template>
