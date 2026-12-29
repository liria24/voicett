<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type {
    StudioBinding,
    StudioConnectedAccount,
    StudioSourceStatus,
} from "~~/shared/types/studio";

const props = defineProps<{
    connectedAccounts: StudioConnectedAccount[];
    providersEnabled: { twitch: boolean; google: boolean };
    bindings: StudioBinding[];
    sources: StudioSourceStatus[];
    busy: boolean;
    resetCounter: number;
}>();

const emit = defineEmits<{
    linkProvider: [provider: "twitch" | "google"];
    upsertBinding: [
        payload: {
            platform: "twitch" | "youtube";
            external_id: string;
            role: "source";
            enabled: boolean;
            config_json?: string;
        },
    ];
    removeBinding: [bindingId: number];
}>();

const youtubeChannelId = ref("");
const youtubeApiKey = ref("");

// Clear form inputs strictly after parent confirms the binding mutation succeeded (M-3).
watch(
    () => props.resetCounter,
    () => {
        youtubeChannelId.value = "";
        youtubeApiKey.value = "";
    },
);

const linkedTwitch = computed(() =>
    props.connectedAccounts.find((acc) => acc.provider === "twitch"),
);
const linkedGoogle = computed(() =>
    props.connectedAccounts.find((acc) => acc.provider === "google"),
);

function sourceStatusFor(platform: string, externalId: string): StudioSourceStatus | undefined {
    return props.sources.find((s) => s.platform === platform && s.external_id === externalId);
}

function sourceStatusLabel(status: StudioSourceStatus | undefined): string {
    if (!status) {
        return t`OBS 接続時に自動で開始`;
    }
    if (status.connected) {
        return t`チャット受信中`;
    }
    if (status.last_error_code === "token_revoked") {
        return t`再ログインが必要です`;
    }
    if (status.last_error_code === "quota_exhausted") {
        return t`本日の上限に達しました`;
    }
    return t`再接続待機中`;
}

function bindLinkedTwitch(): void {
    if (!linkedTwitch.value) {
        return;
    }
    emit("upsertBinding", {
        platform: "twitch",
        external_id: linkedTwitch.value.provider_account_id,
        role: "source",
        enabled: true,
    });
}

function submitYouTubeBinding(): void {
    const channelId = youtubeChannelId.value.trim();
    if (!channelId) {
        return;
    }
    const cfg: Record<string, string> = {};
    if (youtubeApiKey.value.trim()) {
        cfg.api_key = youtubeApiKey.value.trim();
    }
    emit("upsertBinding", {
        platform: "youtube",
        external_id: channelId,
        role: "source",
        enabled: true,
        config_json: JSON.stringify(cfg),
    });
}
</script>

<template>
    <section class="border-t border-(--pub-rule) pt-8">
        <div class="flex flex-wrap items-baseline justify-between gap-2">
            <h2 class="text-[16px] font-semibold tracking-[-0.02em] text-(--pub-ink)">
                {{ t`配信チャット連携` }}
            </h2>
            <span class="text-[12px] text-(--pub-ink-muted)">
                {{ t`OBS が接続されている間だけチャットを受信します` }}
            </span>
        </div>

        <div class="mt-4 grid gap-4 sm:grid-cols-2">
            <div class="border border-(--pub-rule) p-4">
                <div class="flex items-center justify-between gap-2">
                    <h3 class="text-[14px] font-medium text-(--pub-ink)">Twitch</h3>
                    <span class="text-[12px] text-(--pub-ink-muted)">
                        {{ linkedTwitch ? t`連携済み` : t`未連携` }}
                    </span>
                </div>
                <p class="mt-2 text-[12px] leading-[1.6] text-(--pub-ink-muted)">
                    {{
                        linkedTwitch
                            ? t`連携中の Twitch チャンネルをこのワークスペースの読み上げ対象へ追加できます。`
                            : t`Twitch アカウントを連携すると、配信チャットとモデレーション削除をリアルタイムで反映できます。`
                    }}
                </p>
                <div class="mt-3 flex flex-wrap gap-2">
                    <button
                        v-if="linkedTwitch"
                        type="button"
                        :disabled="busy"
                        class="cursor-pointer border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-3.5 py-1.5 text-[12px] font-medium text-(--pub-cta-ink) transition-colors hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        @click="bindLinkedTwitch"
                    >
                        {{ t`この Twitch チャンネルを有効化` }}
                    </button>
                    <button
                        v-if="providersEnabled.twitch"
                        type="button"
                        :disabled="busy"
                        class="cursor-pointer border border-(--pub-rule-strong) px-3 py-1.5 text-[12px] font-medium text-(--pub-ink) transition-colors hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        @click="emit('linkProvider', 'twitch')"
                    >
                        {{ linkedTwitch ? t`Twitch を再連携` : t`Twitch を連携` }}
                    </button>
                </div>
            </div>

            <div class="border border-(--pub-rule) p-4">
                <div class="flex items-center justify-between gap-2">
                    <h3 class="text-[14px] font-medium text-(--pub-ink)">YouTube Live</h3>
                    <span class="text-[12px] text-(--pub-ink-muted)">
                        {{ linkedGoogle ? t`Google 連携済み` : t`未連携` }}
                    </span>
                </div>
                <form class="mt-2.5 space-y-2.5" @submit.prevent="submitYouTubeBinding">
                    <label class="block text-[12px]">
                        <span class="block text-(--pub-ink-muted)">
                            {{ t`チャンネル ID（例: UC...）` }}
                        </span>
                        <input
                            v-model="youtubeChannelId"
                            type="text"
                            maxlength="128"
                            spellcheck="false"
                            placeholder="UC..."
                            class="mt-1 w-full border border-(--pub-rule) bg-transparent px-2.5 py-1.5 text-[12px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        />
                    </label>
                    <label class="block text-[12px]">
                        <span class="block text-(--pub-ink-muted)">
                            {{ t`任意の独自 API キー（長時間の配信向け・任意）` }}
                        </span>
                        <input
                            v-model="youtubeApiKey"
                            type="password"
                            maxlength="128"
                            spellcheck="false"
                            autocomplete="off"
                            :placeholder="t`空欄のままでも利用できます`"
                            class="mt-1 w-full border border-(--pub-rule) bg-transparent px-2.5 py-1.5 text-[12px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        />
                    </label>
                    <div class="flex flex-wrap gap-2">
                        <button
                            type="submit"
                            :disabled="busy || !youtubeChannelId.trim()"
                            class="cursor-pointer border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-3.5 py-1.5 text-[12px] font-medium text-(--pub-cta-ink) transition-colors hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                        >
                            {{ t`YouTube を登録` }}
                        </button>
                        <button
                            v-if="providersEnabled.google && !linkedGoogle"
                            type="button"
                            :disabled="busy"
                            class="cursor-pointer border border-(--pub-rule-strong) px-3 py-1.5 text-[12px] font-medium text-(--pub-ink) transition-colors hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            @click="emit('linkProvider', 'google')"
                        >
                            {{ t`Google を連携` }}
                        </button>
                    </div>
                </form>
            </div>
        </div>

        <ul
            v-if="bindings.length > 0"
            class="mt-4 divide-y divide-(--pub-rule) border-y border-(--pub-rule)"
        >
            <li
                v-for="b in bindings"
                :key="b.binding_id"
                class="flex flex-wrap items-center justify-between gap-3 py-2.5 text-[13px]"
            >
                <div class="min-w-0">
                    <span class="font-medium uppercase text-(--pub-ink)">{{ b.platform }}</span>
                    <span class="ml-2 text-(--pub-ink-muted)">{{ b.external_id }}</span>
                    <span
                        v-if="b.has_api_key"
                        class="ml-2 border border-(--pub-rule) px-1.5 py-0.5 text-[11px] text-(--pub-ink-muted)"
                    >
                        {{ t`独自キー設定済み` }}
                    </span>
                    <span class="ml-2 text-[12px] text-(--pub-ink-muted)">
                        — {{ sourceStatusLabel(sourceStatusFor(b.platform, b.external_id)) }}
                    </span>
                </div>
                <button
                    type="button"
                    :disabled="busy"
                    class="cursor-pointer border border-(--pub-rule) px-2.5 py-1 text-[12px] text-(--pub-ink-muted) transition-colors hover:border-(--pub-err) hover:text-(--pub-err-text) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    @click="emit('removeBinding', b.binding_id)"
                >
                    {{ t`解除` }}
                </button>
            </li>
        </ul>
    </section>
</template>
