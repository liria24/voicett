<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type {
    StudioLocale,
    StudioProvider,
    StudioWorkspace,
    StudioWorkspacePolicy,
} from "~~/shared/types/studio";

const props = defineProps<{
    workspace: StudioWorkspace;
    saving: boolean;
}>();

const emit = defineEmits<{
    save: [
        payload: {
            default_provider: StudioProvider;
            default_voice_id: string;
            default_style_id: number;
            speed_scale: number;
            volume_percent: number;
            max_chars: number;
            locale: StudioLocale;
            policy_json: string;
        },
    ];
}>();

interface VoicevoxPreset {
    styleId: number;
    label: string;
    credit: string;
}

interface NamedVoicePreset {
    id: string;
    label: string;
}

// Synced with Go bundled 0.vvm fallbackStyles in internal/speech/catalog.go.
const voicevoxPresets = computed<readonly VoicevoxPreset[]>(() => [
    { styleId: 3, label: t`ずんだもん（ノーマル）`, credit: "VOICEVOX:ずんだもん" },
    { styleId: 1, label: t`ずんだもん（あまあま）`, credit: "VOICEVOX:ずんだもん" },
    { styleId: 7, label: t`ずんだもん（ツンツン）`, credit: "VOICEVOX:ずんだもん" },
    { styleId: 5, label: t`ずんだもん（セクシー）`, credit: "VOICEVOX:ずんだもん" },
    { styleId: 2, label: t`四国めたん（ノーマル）`, credit: "VOICEVOX:四国めたん" },
    { styleId: 0, label: t`四国めたん（あまあま）`, credit: "VOICEVOX:四国めたん" },
    { styleId: 6, label: t`四国めたん（ツンツン）`, credit: "VOICEVOX:四国めたん" },
    { styleId: 4, label: t`四国めたん（セクシー）`, credit: "VOICEVOX:四国めたん" },
    { styleId: 8, label: t`春日部つむぎ（ノーマル）`, credit: "VOICEVOX:春日部つむぎ" },
    { styleId: 10, label: t`雨晴はう（ノーマル）`, credit: "VOICEVOX:雨晴はう" },
]);

const chibiPresets = computed<readonly NamedVoicePreset[]>(() => [
    { id: "mio", label: t`ミオ（女性・標準）` },
    { id: "yamato", label: t`ヤマト（男性・標準）` },
]);

const openjtalkPresets = computed<readonly NamedVoicePreset[]>(() => [
    { id: "mei_normal", label: t`メイ（ノーマル）` },
    { id: "mei_happy", label: t`メイ（ハッピー）` },
    { id: "mei_angry", label: t`メイ（怒り）` },
    { id: "mei_sad", label: t`メイ（悲しみ）` },
    { id: "mei_bashful", label: t`メイ（照れ）` },
    { id: "takumi_normal", label: t`タクミ（ノーマル）` },
    { id: "takumi_happy", label: t`タクミ（ハッピー）` },
    { id: "takumi_angry", label: t`タクミ（怒り）` },
    { id: "takumi_sad", label: t`タクミ（悲しみ）` },
    { id: "nitech_jp_atr503_m001", label: t`ATR503（男性・標準）` },
]);

const provider = ref<StudioProvider>("voicevox");
const voiceId = ref("mei_normal");
const styleId = ref(3);
const speedScale = ref(1.15);
const volumePercent = ref(100);
const maxChars = ref(60);
const wsLocale = ref<StudioLocale>("ja");
const urlPolicy = ref<"strip" | "omit_counted">("strip");
const filterCommands = ref(true);
const stripMentions = ref(true);
const foldRuns = ref(true);
const userCooldownSec = ref(3);
const creditCopied = ref(false);

let creditCopyTimer: ReturnType<typeof setTimeout> | null = null;

function clearCreditCopyTimer(): void {
    if (creditCopyTimer !== null) {
        clearTimeout(creditCopyTimer);
        creditCopyTimer = null;
    }
}

onBeforeUnmount(() => {
    clearCreditCopyTimer();
});

function parseExistingPolicyObject(rawJson: string): Record<string, unknown> {
    try {
        const raw: unknown = JSON.parse(rawJson || "{}");
        if (typeof raw === "object" && raw !== null && !Array.isArray(raw)) {
            return { ...(raw as Record<string, unknown>) };
        }
    } catch {
        // Fallback to empty object when existing policy_json is malformed.
    }
    return {};
}

function defaultVoiceIdForProvider(p: StudioProvider): string {
    return p === "chibi" ? "mio" : "mei_normal";
}

function syncFromWorkspace(ws: StudioWorkspace): void {
    provider.value = ws.default_provider;
    voiceId.value = ws.default_voice_id || defaultVoiceIdForProvider(ws.default_provider);
    styleId.value = ws.default_style_id;
    speedScale.value = ws.speed_scale;
    volumePercent.value = ws.volume_percent;
    maxChars.value = ws.max_chars;
    wsLocale.value = ws.locale;

    const parsed = parseExistingPolicyObject(ws.policy_json) as StudioWorkspacePolicy;
    urlPolicy.value = parsed.url_policy === "omit_counted" ? "omit_counted" : "strip";
    filterCommands.value = parsed.filter_commands !== false;
    stripMentions.value = parsed.strip_mentions !== false;
    foldRuns.value = parsed.fold_runs !== false;
    userCooldownSec.value =
        typeof parsed.user_cooldown_sec === "number" && Number.isFinite(parsed.user_cooldown_sec)
            ? parsed.user_cooldown_sec
            : 3;
}

watch(
    () => props.workspace,
    (ws) => {
        syncFromWorkspace(ws);
    },
    { immediate: true, deep: true },
);

function onProviderChange(): void {
    if (provider.value === "chibi" && !chibiPresets.value.some((p) => p.id === voiceId.value)) {
        voiceId.value = "mio";
    } else if (
        provider.value === "openjtalk" &&
        !openjtalkPresets.value.some((p) => p.id === voiceId.value)
    ) {
        voiceId.value = "mei_normal";
    }
}

const activeVoicePresets = computed<readonly NamedVoicePreset[]>(() =>
    provider.value === "chibi" ? chibiPresets.value : openjtalkPresets.value,
);

const hasCustomStyleId = computed<boolean>(
    () =>
        provider.value === "voicevox" &&
        !voicevoxPresets.value.some((p) => p.styleId === styleId.value),
);

const hasCustomVoiceId = computed<boolean>(
    () =>
        provider.value !== "voicevox" &&
        voiceId.value.trim().length > 0 &&
        !activeVoicePresets.value.some((p) => p.id === voiceId.value),
);

const matchedVoicevoxPreset = computed<VoicevoxPreset | undefined>(() =>
    voicevoxPresets.value.find((p) => p.styleId === styleId.value),
);

const creditAttribution = computed<string>(() => {
    if (provider.value !== "voicevox") {
        return "";
    }
    return matchedVoicevoxPreset.value?.credit ?? "";
});

async function copyCredit(): Promise<void> {
    if (!import.meta.client || !creditAttribution.value) {
        return;
    }
    try {
        await navigator.clipboard.writeText(creditAttribution.value);
        creditCopied.value = true;
        clearCreditCopyTimer();
        creditCopyTimer = setTimeout(() => {
            creditCopied.value = false;
            creditCopyTimer = null;
        }, 2000);
    } catch {
        // Clipboard permission denied; user can copy text manually from code block.
    }
}

function submitSettings(): void {
    // Merge into existing policy_json object so fields like `wait_ttl_sec` are preserved (M-4).
    const mergedPolicy: Record<string, unknown> = {
        ...parseExistingPolicyObject(props.workspace.policy_json),
        url_policy: urlPolicy.value,
        filter_commands: filterCommands.value,
        strip_mentions: stripMentions.value,
        fold_runs: foldRuns.value,
        user_cooldown_sec: Math.min(60, Math.max(0, Number(userCooldownSec.value) || 0)),
    };
    const resolvedVoiceId = voiceId.value.trim() || defaultVoiceIdForProvider(provider.value);
    emit("save", {
        default_provider: provider.value,
        default_voice_id: resolvedVoiceId,
        default_style_id: Math.max(0, Math.trunc(Number(styleId.value) || 0)),
        speed_scale: Math.min(2, Math.max(0.5, Number(speedScale.value) || 1.15)),
        volume_percent: Math.min(200, Math.max(10, Math.trunc(Number(volumePercent.value) || 100))),
        max_chars: Math.min(200, Math.max(10, Math.trunc(Number(maxChars.value) || 60))),
        locale: wsLocale.value,
        policy_json: JSON.stringify(mergedPolicy),
    });
}
</script>

<template>
    <section class="border-t border-(--pub-rule) pt-8">
        <div class="flex flex-wrap items-baseline justify-between gap-2">
            <h2 class="text-[16px] font-semibold tracking-[-0.02em] text-(--pub-ink)">
                {{ t`音声・読み上げフィルタ設定` }}
            </h2>
            <span class="text-[12px] text-(--pub-ink-muted)">
                {{ t`変更は配信中の読み上げにも即時反映されます` }}
            </span>
        </div>

        <form class="mt-5 space-y-5" @submit.prevent="submitSettings">
            <div class="grid gap-4 sm:grid-cols-2">
                <label class="block text-[13px]">
                    <span class="block text-(--pub-ink-muted)">{{ t`音声エンジン` }}</span>
                    <select
                        v-model="provider"
                        class="mt-1.5 w-full border border-(--pub-rule) bg-(--pub-canvas) px-3 py-2 text-[13px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        @change="onProviderChange"
                    >
                        <option value="voicevox">{{ t`VOICEVOX（標準・高音質）` }}</option>
                        <option value="chibi">{{ t`Chibi-TTS（軽量）` }}</option>
                        <option value="openjtalk">{{ t`Open JTalk（超軽量）` }}</option>
                    </select>
                </label>

                <label v-if="provider === 'voicevox'" class="block text-[13px]">
                    <span class="block text-(--pub-ink-muted)">{{ t`話者プリセット` }}</span>
                    <select
                        v-model.number="styleId"
                        class="mt-1.5 w-full border border-(--pub-rule) bg-(--pub-canvas) px-3 py-2 text-[13px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    >
                        <option
                            v-for="preset in voicevoxPresets"
                            :key="preset.styleId"
                            :value="preset.styleId"
                        >
                            {{ preset.label }}
                        </option>
                        <option v-if="hasCustomStyleId" :value="styleId">
                            {{ t`現在の設定（カスタム話者）` }}
                        </option>
                    </select>
                </label>

                <label v-else class="block text-[13px]">
                    <span class="block text-(--pub-ink-muted)">{{ t`ボイス` }}</span>
                    <select
                        v-model="voiceId"
                        class="mt-1.5 w-full border border-(--pub-rule) bg-(--pub-canvas) px-3 py-2 text-[13px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    >
                        <option
                            v-for="preset in activeVoicePresets"
                            :key="preset.id"
                            :value="preset.id"
                        >
                            {{ preset.label }}
                        </option>
                        <option v-if="hasCustomVoiceId" :value="voiceId">
                            {{ voiceId }}
                        </option>
                    </select>
                </label>
            </div>

            <div class="grid gap-4 sm:grid-cols-4">
                <label class="block text-[13px]">
                    <span class="block text-(--pub-ink-muted)">
                        {{ t`話速` }} ({{ speedScale.toFixed(2) }}x)
                    </span>
                    <input
                        v-model.number="speedScale"
                        type="range"
                        min="0.5"
                        max="2.0"
                        step="0.05"
                        class="mt-2.5 w-full accent-(--pub-ink)"
                    />
                </label>

                <label class="block text-[13px]">
                    <span class="block text-(--pub-ink-muted)">
                        {{ t`音量` }} ({{ volumePercent }}%)
                    </span>
                    <input
                        v-model.number="volumePercent"
                        type="range"
                        min="10"
                        max="200"
                        step="5"
                        class="mt-2.5 w-full accent-(--pub-ink)"
                    />
                </label>

                <label class="block text-[13px]">
                    <span class="block text-(--pub-ink-muted)">{{ t`最大文字数` }}</span>
                    <input
                        v-model.number="maxChars"
                        type="number"
                        min="10"
                        max="200"
                        class="mt-1.5 w-full border border-(--pub-rule) bg-transparent px-3 py-1.5 text-[13px] tabular-nums text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    />
                </label>

                <label class="block text-[13px]">
                    <span class="block text-(--pub-ink-muted)">{{ t`連投間隔（秒）` }}</span>
                    <input
                        v-model.number="userCooldownSec"
                        type="number"
                        min="0"
                        max="60"
                        step="1"
                        class="mt-1.5 w-full border border-(--pub-rule) bg-transparent px-3 py-1.5 text-[13px] tabular-nums text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    />
                </label>
            </div>

            <fieldset class="space-y-2.5 border border-(--pub-rule) p-4">
                <legend class="px-1 text-[12px] text-(--pub-ink-muted)">
                    {{ t`コメント前処理` }}
                </legend>
                <div class="grid gap-3 sm:grid-cols-2">
                    <label class="block text-[13px]">
                        <span class="block text-(--pub-ink-muted)">{{ t`URL の扱い` }}</span>
                        <select
                            v-model="urlPolicy"
                            class="mt-1 w-full border border-(--pub-rule) bg-(--pub-canvas) px-2.5 py-1.5 text-[13px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        >
                            <option value="strip">
                                {{ t`URL を読み上げない（スパム対策・推奨）` }}
                            </option>
                            <option value="omit_counted">
                                {{ t`「URL省略」と読み上げる` }}
                            </option>
                        </select>
                    </label>

                    <label class="block text-[13px]">
                        <span class="block text-(--pub-ink-muted)">{{ t`表示言語` }}</span>
                        <select
                            v-model="wsLocale"
                            class="mt-1 w-full border border-(--pub-rule) bg-(--pub-canvas) px-2.5 py-1.5 text-[13px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        >
                            <option value="ja">日本語</option>
                            <option value="en">English</option>
                        </select>
                    </label>
                </div>

                <div class="flex flex-wrap gap-x-6 gap-y-2 pt-1 text-[13px]">
                    <label class="inline-flex cursor-pointer items-center gap-2">
                        <input
                            v-model="filterCommands"
                            type="checkbox"
                            class="h-4 w-4 accent-(--pub-ink)"
                        />
                        <span>{{ t`!コマンドを除外` }}</span>
                    </label>
                    <label class="inline-flex cursor-pointer items-center gap-2">
                        <input
                            v-model="stripMentions"
                            type="checkbox"
                            class="h-4 w-4 accent-(--pub-ink)"
                        />
                        <span>{{ t`@メンションを除外` }}</span>
                    </label>
                    <label class="inline-flex cursor-pointer items-center gap-2">
                        <input
                            v-model="foldRuns"
                            type="checkbox"
                            class="h-4 w-4 accent-(--pub-ink)"
                        />
                        <span>{{ t`連続文字（草・888 等）を短縮` }}</span>
                    </label>
                </div>
            </fieldset>

            <div
                v-if="provider === 'voicevox'"
                class="flex flex-wrap items-center justify-between gap-3 border border-(--pub-rule) px-4 py-3 text-[12px]"
            >
                <div class="min-w-0">
                    <p class="font-medium text-(--pub-ink)">
                        {{ t`配信概要欄へのクレジット表記（VOICEVOX 利用規約）` }}
                    </p>
                    <p v-if="creditAttribution" class="mt-0.5 text-(--pub-ink-muted)">
                        <code>{{ creditAttribution }}</code>
                    </p>
                    <p v-else class="mt-0.5 text-(--pub-ink-muted)">
                        {{
                            t`VOICEVOX:<キャラクター名> の形式で、ご利用中の話者名を配信概要欄へご記載ください。`
                        }}
                    </p>
                </div>
                <button
                    v-if="creditAttribution"
                    type="button"
                    class="cursor-pointer border border-(--pub-rule-strong) px-3 py-1.5 text-[12px] font-medium text-(--pub-ink) transition-colors hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    @click="copyCredit"
                >
                    <span aria-live="polite">
                        {{ creditCopied ? t`コピーしました` : t`クレジットをコピー` }}
                    </span>
                </button>
            </div>

            <div class="flex justify-end">
                <button
                    type="submit"
                    :disabled="saving"
                    class="cursor-pointer border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-5 py-2 text-[13px] font-medium text-(--pub-cta-ink) transition-colors hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                >
                    {{ saving ? t`保存中…` : t`音声設定を保存` }}
                </button>
            </div>
        </form>
    </section>
</template>
