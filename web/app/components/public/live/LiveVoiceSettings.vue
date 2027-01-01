<script setup lang="ts">
import { t } from "vite-hub/i18n";
import {
    creditAttributionForLiveVoiceKey,
    decodeLiveVoiceKey,
    DEFAULT_LIVE_VOICE_KEY,
    encodeLiveVoiceKey,
} from "~~/shared/constants/live-voices";
import type {
    LiveLocale,
    LiveProvider,
    LiveWorkspace,
    LiveWorkspacePolicy,
} from "~~/shared/types/live";

const props = defineProps<{
    workspace: LiveWorkspace;
    saving: boolean;
}>();

const emit = defineEmits<{
    save: [
        payload: {
            default_provider: LiveProvider;
            default_voice_id: string;
            default_style_id: number;
            speed_scale: number;
            volume_percent: number;
            max_chars: number;
            locale: LiveLocale;
            policy_json: string;
        },
    ];
}>();

const voiceGroups = useLiveVoiceGroups();

const selectedVoiceKey = ref(DEFAULT_LIVE_VOICE_KEY);
const speedScale = ref(1.15);
const volumePercent = ref(100);
const maxChars = ref(60);
const wsLocale = ref<LiveLocale>("ja");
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

function syncFromWorkspace(ws: LiveWorkspace): void {
    selectedVoiceKey.value = encodeLiveVoiceKey(
        ws.default_provider,
        ws.default_voice_id,
        ws.default_style_id,
    );
    speedScale.value = ws.speed_scale;
    volumePercent.value = ws.volume_percent;
    maxChars.value = ws.max_chars;
    wsLocale.value = ws.locale;

    const parsed = parseExistingPolicyObject(ws.policy_json) as LiveWorkspacePolicy;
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
    [
        () => props.workspace.workspace_id,
        () => props.workspace.default_provider,
        () => props.workspace.default_voice_id,
        () => props.workspace.default_style_id,
        () => props.workspace.speed_scale,
        () => props.workspace.volume_percent,
        () => props.workspace.max_chars,
        () => props.workspace.locale,
        () => props.workspace.policy_json,
    ],
    () => {
        syncFromWorkspace(props.workspace);
    },
    { immediate: true },
);

const isCustomVoiceKey = computed<boolean>(() => {
    const current = selectedVoiceKey.value;
    return !voiceGroups.value.some((group) => group.options.some((opt) => opt.key === current));
});

const decodedVoice = computed(() => decodeLiveVoiceKey(selectedVoiceKey.value));
const isVoicevoxSelected = computed(() => decodedVoice.value.default_provider === "voicevox");
const creditAttribution = computed(() => creditAttributionForLiveVoiceKey(selectedVoiceKey.value));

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
    const decoded = decodeLiveVoiceKey(selectedVoiceKey.value);
    emit("save", {
        default_provider: decoded.default_provider,
        default_voice_id: decoded.default_voice_id,
        default_style_id: decoded.default_style_id,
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
            <span class="text-[13px] text-(--pub-ink-muted)">
                {{ t`変更は配信中の読み上げにも即時反映されます` }}
            </span>
        </div>

        <form class="mt-5 space-y-6" @submit.prevent="submitSettings">
            <label class="block text-[13px] sm:max-w-md">
                <span class="block text-(--pub-ink-muted)">{{ t`話者プリセット` }}</span>
                <select
                    v-model="selectedVoiceKey"
                    class="mt-1.5 h-10 w-full border border-(--pub-rule) bg-(--pub-canvas) px-3 text-[14px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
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
                    <option v-if="isCustomVoiceKey" :value="selectedVoiceKey">
                        {{ t`現在の設定（カスタム話者）` }}
                    </option>
                </select>
            </label>

            <div class="grid gap-5 sm:grid-cols-4">
                <label class="block text-[13px]">
                    <span class="block text-(--pub-ink-muted)">
                        {{ t`話速` }} (<span class="tabular-nums text-(--pub-ink)">{{
                            speedScale.toFixed(2)
                        }}</span>x)
                    </span>
                    <input
                        v-model.number="speedScale"
                        type="range"
                        min="0.5"
                        max="2.0"
                        step="0.05"
                        class="mt-3 w-full accent-(--pub-ink)"
                    />
                </label>

                <label class="block text-[13px]">
                    <span class="block text-(--pub-ink-muted)">
                        {{ t`音量` }} (<span class="tabular-nums text-(--pub-ink)">{{
                            volumePercent
                        }}</span>%)
                    </span>
                    <input
                        v-model.number="volumePercent"
                        type="range"
                        min="10"
                        max="200"
                        step="5"
                        class="mt-3 w-full accent-(--pub-ink)"
                    />
                </label>

                <label class="block text-[13px]">
                    <span class="block text-(--pub-ink-muted)">{{ t`最大文字数` }}</span>
                    <input
                        v-model.number="maxChars"
                        type="number"
                        min="10"
                        max="200"
                        class="mt-1.5 h-9 w-full border border-(--pub-rule) bg-transparent px-3 text-[14px] tabular-nums text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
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
                        class="mt-1.5 h-9 w-full border border-(--pub-rule) bg-transparent px-3 text-[14px] tabular-nums text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    />
                </label>
            </div>

            <fieldset class="space-y-3.5 border-t border-(--pub-rule) pt-5">
                <legend class="text-[14px] font-medium text-(--pub-ink)">
                    {{ t`コメント前処理` }}
                </legend>
                <div class="grid gap-4 sm:grid-cols-2">
                    <label class="block text-[13px]">
                        <span class="block text-(--pub-ink-muted)">{{ t`URL の扱い` }}</span>
                        <select
                            v-model="urlPolicy"
                            class="mt-1.5 h-9 w-full border border-(--pub-rule) bg-(--pub-canvas) px-3 text-[14px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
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
                            class="mt-1.5 h-9 w-full border border-(--pub-rule) bg-(--pub-canvas) px-3 text-[14px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        >
                            <option value="ja">日本語</option>
                            <option value="en">English</option>
                        </select>
                    </label>
                </div>

                <div class="flex flex-wrap gap-x-6 gap-y-2.5 pt-1 text-[14px]">
                    <label class="inline-flex cursor-pointer items-center gap-2">
                        <input
                            v-model="filterCommands"
                            type="checkbox"
                            class="size-4 accent-(--pub-ink)"
                        />
                        <span>{{ t`!コマンドを除外` }}</span>
                    </label>
                    <label class="inline-flex cursor-pointer items-center gap-2">
                        <input
                            v-model="stripMentions"
                            type="checkbox"
                            class="size-4 accent-(--pub-ink)"
                        />
                        <span>{{ t`@メンションを除外` }}</span>
                    </label>
                    <label class="inline-flex cursor-pointer items-center gap-2">
                        <input
                            v-model="foldRuns"
                            type="checkbox"
                            class="size-4 accent-(--pub-ink)"
                        />
                        <span>{{ t`連続文字（草・888 等）を短縮` }}</span>
                    </label>
                </div>
            </fieldset>

            <div
                v-if="isVoicevoxSelected"
                class="flex flex-wrap items-center justify-between gap-3 border-t border-(--pub-rule) pt-4 text-[13px]"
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
                    class="h-9 cursor-pointer border border-(--pub-rule-strong) px-3.5 text-[13px] font-medium text-(--pub-ink) transition-colors duration-150 hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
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
                    class="h-10 cursor-pointer border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-5 text-[14px] font-medium text-(--pub-cta-ink) transition-colors duration-150 hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                >
                    {{ saving ? t`保存中…` : t`音声設定を保存` }}
                </button>
            </div>
        </form>
    </section>
</template>
