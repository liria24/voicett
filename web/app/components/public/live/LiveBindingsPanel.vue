<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { LiveBinding, LiveConnectedAccount, LiveSourceStatus } from "~~/shared/types/live";

const props = defineProps<{
    connectedAccounts: LiveConnectedAccount[];
    providersEnabled: { twitch: boolean; google: boolean };
    bindings: LiveBinding[];
    sources: LiveSourceStatus[];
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

const twitchBindings = computed(() => props.bindings.filter((b) => b.platform === "twitch"));
const youtubeBindings = computed(() => props.bindings.filter((b) => b.platform === "youtube"));

function sourceStatusFor(platform: string, externalId: string): LiveSourceStatus | undefined {
    return props.sources.find((s) => s.platform === platform && s.external_id === externalId);
}

function sourceStatusLabel(status: LiveSourceStatus | undefined): string {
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

function isTokenRevoked(platform: string, externalId: string): boolean {
    return sourceStatusFor(platform, externalId)?.last_error_code === "token_revoked";
}

const hasRevokedTwitch = computed(() =>
    twitchBindings.value.some((b) => isTokenRevoked("twitch", b.external_id)),
);
const hasRevokedYouTube = computed(() =>
    youtubeBindings.value.some((b) => !b.has_api_key && isTokenRevoked("youtube", b.external_id)),
);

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
            <span class="text-[13px] text-(--pub-ink-muted)">
                {{ t`OBS が接続されている間だけチャットを受信します` }}
            </span>
        </div>

        <div class="mt-5 grid gap-4 sm:grid-cols-2">
            <!-- Twitch Card -->
            <div class="flex flex-col justify-between border border-(--pub-rule) p-5">
                <template v-if="twitchBindings.length > 0">
                    <div>
                        <div class="flex items-baseline justify-between gap-2">
                            <h3 class="text-[14px] font-medium text-(--pub-ink)">Twitch</h3>
                            <span
                                class="text-[13px] font-medium"
                                :class="
                                    hasRevokedTwitch
                                        ? 'text-(--pub-err-text)'
                                        : 'text-(--pub-ok-text)'
                                "
                            >
                                {{ hasRevokedTwitch ? t`要再連携` : t`連携中` }}
                            </span>
                        </div>

                        <div class="mt-3 space-y-3">
                            <div
                                v-for="b in twitchBindings"
                                :key="b.binding_id"
                                class="flex flex-col gap-3"
                            >
                                <div class="space-y-1">
                                    <p
                                        class="break-all text-[14px] font-medium tabular-nums text-(--pub-ink)"
                                    >
                                        {{ b.external_id }}
                                    </p>
                                    <p class="text-[13px] text-(--pub-ink-muted)">
                                        {{
                                            sourceStatusLabel(
                                                sourceStatusFor("twitch", b.external_id),
                                            )
                                        }}
                                    </p>
                                </div>
                                <div class="flex flex-wrap justify-end gap-2">
                                    <button
                                        v-if="
                                            providersEnabled.twitch &&
                                            isTokenRevoked('twitch', b.external_id)
                                        "
                                        type="button"
                                        :disabled="busy"
                                        class="h-8 cursor-pointer border border-(--pub-rule-strong) px-3 text-[13px] font-medium text-(--pub-ink) transition-colors duration-150 hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                        @click="emit('linkProvider', 'twitch')"
                                    >
                                        {{ t`Twitch を再連携` }}
                                    </button>
                                    <button
                                        type="button"
                                        :disabled="busy"
                                        class="h-8 cursor-pointer border border-(--pub-rule) px-3 text-[13px] text-(--pub-ink-muted) transition-colors duration-150 hover:border-(--pub-err) hover:text-(--pub-err-text) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                        @click="emit('removeBinding', b.binding_id)"
                                    >
                                        {{ t`解除` }}
                                    </button>
                                </div>
                            </div>
                        </div>
                    </div>
                </template>

                <template v-else-if="linkedTwitch">
                    <div>
                        <div class="flex items-baseline justify-between gap-2">
                            <h3 class="text-[14px] font-medium text-(--pub-ink)">Twitch</h3>
                            <span class="text-[13px] text-(--pub-ink-muted)">
                                {{ t`未設定` }}
                            </span>
                        </div>
                        <p class="mt-2.5 text-[13px] leading-[1.6] text-(--pub-ink-muted)">
                            {{
                                t`連携中の Twitch アカウントをこのワークスペースの読み上げ対象に設定します。`
                            }}
                        </p>
                    </div>
                    <div class="mt-5 flex flex-wrap gap-2">
                        <button
                            type="button"
                            :disabled="busy"
                            class="h-9 cursor-pointer border border-(--pub-rule-strong) px-3.5 text-[13px] font-medium text-(--pub-ink) transition-colors duration-150 hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                            @click="bindLinkedTwitch"
                        >
                            {{ t`このチャンネルを有効化` }}
                        </button>
                    </div>
                </template>

                <template v-else>
                    <div>
                        <div class="flex items-baseline justify-between gap-2">
                            <h3 class="text-[14px] font-medium text-(--pub-ink)">Twitch</h3>
                            <span class="text-[13px] text-(--pub-ink-muted)">
                                {{ t`未連携` }}
                            </span>
                        </div>
                        <p class="mt-2.5 text-[13px] leading-[1.6] text-(--pub-ink-muted)">
                            {{
                                t`Twitch アカウントを連携すると、配信チャットを読み上げ対象に追加できます。`
                            }}
                        </p>
                    </div>
                    <div v-if="providersEnabled.twitch" class="mt-5 flex flex-wrap gap-2">
                        <button
                            type="button"
                            :disabled="busy"
                            class="h-9 cursor-pointer border border-(--pub-rule-strong) px-3.5 text-[13px] font-medium text-(--pub-ink) transition-colors duration-150 hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                            @click="emit('linkProvider', 'twitch')"
                        >
                            {{ t`Twitch を連携` }}
                        </button>
                    </div>
                </template>
            </div>

            <!-- YouTube Live Card -->
            <div class="flex flex-col justify-between border border-(--pub-rule) p-5">
                <template v-if="youtubeBindings.length > 0">
                    <div>
                        <div class="flex items-baseline justify-between gap-2">
                            <h3 class="text-[14px] font-medium text-(--pub-ink)">YouTube Live</h3>
                            <span
                                class="text-[13px] font-medium"
                                :class="
                                    hasRevokedYouTube
                                        ? 'text-(--pub-err-text)'
                                        : 'text-(--pub-ok-text)'
                                "
                            >
                                {{ hasRevokedYouTube ? t`要再連携` : t`連携中` }}
                            </span>
                        </div>

                        <div class="mt-3 space-y-3">
                            <div
                                v-for="b in youtubeBindings"
                                :key="b.binding_id"
                                class="flex flex-col gap-3"
                            >
                                <div class="space-y-1">
                                    <p class="break-all text-[14px] font-medium text-(--pub-ink)">
                                        {{ b.external_id }}
                                    </p>
                                    <p class="text-[13px] text-(--pub-ink-muted)">
                                        {{
                                            sourceStatusLabel(
                                                sourceStatusFor("youtube", b.external_id),
                                            )
                                        }}<template v-if="b.has_api_key">
                                            / {{ t`独自 API キー使用中` }}
                                        </template>
                                    </p>
                                </div>
                                <div class="flex flex-wrap justify-end gap-2">
                                    <button
                                        v-if="
                                            providersEnabled.google &&
                                            !b.has_api_key &&
                                            isTokenRevoked('youtube', b.external_id)
                                        "
                                        type="button"
                                        :disabled="busy"
                                        class="h-8 cursor-pointer border border-(--pub-rule-strong) px-3 text-[13px] font-medium text-(--pub-ink) transition-colors duration-150 hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                        @click="emit('linkProvider', 'google')"
                                    >
                                        {{ t`Google を再連携` }}
                                    </button>
                                    <button
                                        type="button"
                                        :disabled="busy"
                                        class="h-8 cursor-pointer border border-(--pub-rule) px-3 text-[13px] text-(--pub-ink-muted) transition-colors duration-150 hover:border-(--pub-err) hover:text-(--pub-err-text) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                        @click="emit('removeBinding', b.binding_id)"
                                    >
                                        {{ t`解除` }}
                                    </button>
                                </div>
                            </div>
                        </div>
                    </div>
                </template>

                <template v-else>
                    <div>
                        <div class="flex items-baseline justify-between gap-2">
                            <h3 class="text-[14px] font-medium text-(--pub-ink)">YouTube Live</h3>
                            <span class="text-[13px] text-(--pub-ink-muted)">
                                {{ linkedGoogle ? t`未設定` : t`未連携` }}
                            </span>
                        </div>
                        <form class="mt-3 space-y-3" @submit.prevent="submitYouTubeBinding">
                            <label class="block text-[13px]">
                                <span class="block text-(--pub-ink-muted)">
                                    {{ t`チャンネル ID（例: UC...）` }}
                                </span>
                                <input
                                    v-model="youtubeChannelId"
                                    type="text"
                                    maxlength="128"
                                    spellcheck="false"
                                    placeholder="UC..."
                                    class="mt-1 h-9 w-full border border-(--pub-rule) bg-transparent px-3 text-[14px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                />
                            </label>
                            <label class="block text-[13px]">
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
                                    class="mt-1 h-9 w-full border border-(--pub-rule) bg-transparent px-3 text-[14px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                />
                            </label>
                            <div class="flex flex-wrap gap-2 pt-1">
                                <button
                                    type="submit"
                                    :disabled="busy || !youtubeChannelId.trim()"
                                    class="h-9 cursor-pointer border border-(--pub-rule-strong) px-3.5 text-[13px] font-medium text-(--pub-ink) transition-colors duration-150 hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                >
                                    {{ t`YouTube を登録` }}
                                </button>
                                <button
                                    v-if="providersEnabled.google && !linkedGoogle"
                                    type="button"
                                    :disabled="busy"
                                    class="h-9 cursor-pointer border border-(--pub-rule) px-3.5 text-[13px] text-(--pub-ink-muted) transition-colors duration-150 hover:border-(--pub-rule-strong) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                                    @click="emit('linkProvider', 'google')"
                                >
                                    {{ t`Google を連携` }}
                                </button>
                            </div>
                        </form>
                    </div>
                </template>
            </div>
        </div>
    </section>
</template>
