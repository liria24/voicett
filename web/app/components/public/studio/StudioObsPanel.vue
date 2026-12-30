<script setup lang="ts">
import { t } from "vite-hub/i18n";
import { buildObsOverlayFragmentUrl } from "~~/shared/types/studio";
import type { StudioSession, StudioSessionStatus } from "~~/shared/types/studio";

const props = defineProps<{
    sessions: StudioSession[];
    sessionStatuses: StudioSessionStatus[];
    transientTokens: Record<string, string>;
    busy: boolean;
}>();

const emit = defineEmits<{
    create: [];
    rotate: [sessionId: string];
    toggleCaption: [sessionId: string, enabled: boolean];
    toggleCreditBadge: [sessionId: string, enabled: boolean];
    remove: [sessionId: string];
}>();

const copiedSessionId = ref<string | null>(null);
const revealedSessionId = ref<string | null>(null);
const pendingConfirm = ref<{ kind: "rotate" | "remove"; sessionId: string } | null>(null);

let copyResetTimer: ReturnType<typeof setTimeout> | null = null;

function clearCopyTimer(): void {
    if (copyResetTimer !== null) {
        clearTimeout(copyResetTimer);
        copyResetTimer = null;
    }
}

// Re-mask newly rotated or replaced tokens automatically so plaintext tokens are never shown unprompted.
watch(
    () => props.transientTokens,
    (next, prev) => {
        const revealed = revealedSessionId.value;
        if (!revealed) {
            return;
        }
        if (!next[revealed] || (prev && next[revealed] !== prev[revealed])) {
            revealedSessionId.value = null;
        }
    },
);

watch(
    () => props.sessions.map((s) => s.session_id).join(","),
    () => {
        revealedSessionId.value = null;
        pendingConfirm.value = null;
    },
);

onBeforeUnmount(() => {
    clearCopyTimer();
    revealedSessionId.value = null;
    pendingConfirm.value = null;
});

function statusFor(sessionId: string): StudioSessionStatus | undefined {
    return props.sessionStatuses.find((s) => s.session_id === sessionId);
}

function overlayUrlFor(sessionId: string): string {
    const rawToken = props.transientTokens[sessionId];
    if (!rawToken || !import.meta.client) {
        return "";
    }
    return buildObsOverlayFragmentUrl(window.location.origin, rawToken);
}

async function copyOverlayUrl(sessionId: string): Promise<void> {
    const url = overlayUrlFor(sessionId);
    if (!url || !import.meta.client) {
        return;
    }
    try {
        await navigator.clipboard.writeText(url);
        copiedSessionId.value = sessionId;
        clearCopyTimer();
        copyResetTimer = setTimeout(() => {
            if (copiedSessionId.value === sessionId) {
                copiedSessionId.value = null;
            }
            copyResetTimer = null;
        }, 2500);
    } catch {
        // Reveal URL so user can copy manually if clipboard write is blocked.
        revealedSessionId.value = sessionId;
    }
}

function toggleReveal(sessionId: string): void {
    revealedSessionId.value = revealedSessionId.value === sessionId ? null : sessionId;
}

function requestConfirm(kind: "rotate" | "remove", sessionId: string): void {
    pendingConfirm.value = { kind, sessionId };
}

function executeConfirmed(): void {
    const action = pendingConfirm.value;
    if (!action) {
        return;
    }
    pendingConfirm.value = null;
    if (action.kind === "rotate") {
        revealedSessionId.value = null;
        emit("rotate", action.sessionId);
    } else {
        emit("remove", action.sessionId);
    }
}

function handleFlagChange(event: Event, kind: "caption" | "credit", sess: StudioSession): void {
    const input = event.target as HTMLInputElement | null;
    if (!input) {
        return;
    }
    const nextValue = input.checked;
    const currentValue = kind === "caption" ? sess.caption_enabled : sess.credit_badge_enabled;
    // Revert DOM checkbox immediately so failed PATCHes never leave UI out of sync with server state.
    input.checked = currentValue;
    if (props.busy || nextValue === currentValue) {
        return;
    }
    if (kind === "caption") {
        emit("toggleCaption", sess.session_id, nextValue);
    } else {
        emit("toggleCreditBadge", sess.session_id, nextValue);
    }
}
</script>

<template>
    <section class="border-t border-(--pub-rule) pt-8">
        <div class="flex flex-wrap items-center justify-between gap-3">
            <div>
                <h2 class="text-[16px] font-semibold tracking-[-0.02em] text-(--pub-ink)">
                    {{ t`OBS ブラウザソース` }}
                </h2>
                <p class="mt-1 text-[12px] leading-[1.6] text-(--pub-ink-muted)">
                    {{
                        t`発行された URL を OBS の「ブラウザ」ソースへ貼り付けるだけで音声が再生されます（配信画面への映り込み防止のため既定でマスク表示されます）。`
                    }}
                </p>
            </div>
            <button
                type="button"
                :disabled="busy || sessions.length >= 4"
                class="cursor-pointer border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-4 py-2 text-[13px] font-medium text-(--pub-cta-ink) transition-colors hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                @click="emit('create')"
            >
                {{ t`新しい OBS URL を発行` }}
            </button>
        </div>

        <div
            v-if="sessions.length === 0"
            class="mt-5 border border-(--pub-rule) p-5 text-[13px] text-(--pub-ink-muted)"
        >
            {{
                t`まだ OBS セッションがありません。「新しい OBS URL を発行」から読み上げ用 URL を作成してください。`
            }}
        </div>

        <ul v-else class="mt-5 space-y-4">
            <li
                v-for="sess in sessions"
                :key="sess.session_id"
                class="border border-(--pub-rule) p-4"
            >
                <div class="flex flex-wrap items-center justify-between gap-3">
                    <div class="flex flex-wrap items-center gap-2.5 text-[13px]">
                        <span
                            class="inline-block h-2 w-2 rounded-full"
                            :class="
                                (statusFor(sess.session_id)?.obs_clients ?? 0) > 0
                                    ? 'bg-(--pub-ok)'
                                    : 'bg-(--pub-bar-empty)'
                            "
                            aria-hidden="true"
                        />
                        <span class="font-medium text-(--pub-ink)">
                            {{
                                (statusFor(sess.session_id)?.obs_clients ?? 0) > 0
                                    ? t`OBS 接続中`
                                    : t`待機中（OBS 未接続）`
                            }}
                        </span>
                        <span class="text-[12px] tabular-nums text-(--pub-ink-muted)">
                            ({{ statusFor(sess.session_id)?.obs_clients ?? 0 }} {{ t`タブ` }})
                        </span>
                    </div>

                    <div class="flex flex-wrap items-center gap-2">
                        <template
                            v-if="pendingConfirm && pendingConfirm.sessionId === sess.session_id"
                        >
                            <span class="text-[12px] text-(--pub-err-text)">
                                {{
                                    pendingConfirm.kind === "rotate"
                                        ? t`接続中の OBS は即切断されます。再発行しますか？`
                                        : t`この OBS セッションを削除しますか？`
                                }}
                            </span>
                            <button
                                type="button"
                                :disabled="busy"
                                class="cursor-pointer border border-(--pub-err) px-2.5 py-1 text-[12px] font-medium text-(--pub-err-text) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                @click="executeConfirmed"
                            >
                                {{
                                    pendingConfirm.kind === "rotate" ? t`再発行を実行` : t`削除する`
                                }}
                            </button>
                            <button
                                type="button"
                                :disabled="busy"
                                class="cursor-pointer border border-(--pub-rule) px-2.5 py-1 text-[12px] text-(--pub-ink-muted) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                @click="pendingConfirm = null"
                            >
                                {{ t`キャンセル` }}
                            </button>
                        </template>
                        <template v-else>
                            <button
                                type="button"
                                :disabled="busy"
                                class="cursor-pointer border border-(--pub-rule-strong) px-3 py-1 text-[12px] font-medium text-(--pub-ink) transition-colors hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                @click="requestConfirm('rotate', sess.session_id)"
                            >
                                {{ t`URL を再発行（旧 URL 無効化）` }}
                            </button>
                            <button
                                type="button"
                                :disabled="busy"
                                class="cursor-pointer border border-(--pub-rule) px-2.5 py-1 text-[12px] text-(--pub-ink-muted) transition-colors hover:border-(--pub-err) hover:text-(--pub-err-text) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                                @click="requestConfirm('remove', sess.session_id)"
                            >
                                {{ t`削除` }}
                            </button>
                        </template>
                    </div>
                </div>

                <div
                    v-if="transientTokens[sess.session_id]"
                    class="mt-3 border border-(--pub-rule-strong) p-3 text-[12px]"
                >
                    <p class="font-medium text-(--pub-ink)">
                        {{ t`OBS ブラウザソース URL（この画面を離れると再表示できません）` }}
                    </p>
                    <div class="mt-2 flex flex-wrap items-center gap-2">
                        <code
                            class="min-w-0 flex-1 overflow-x-auto border border-(--pub-rule) px-2.5 py-1.5 text-[12px] text-(--pub-ink)"
                        >
                            {{
                                revealedSessionId === sess.session_id
                                    ? overlayUrlFor(sess.session_id)
                                    : "https://…/overlay/v1#token=••••••••••••••••"
                            }}
                        </code>
                        <button
                            type="button"
                            class="cursor-pointer border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-3 py-1.5 text-[12px] font-medium text-(--pub-cta-ink) transition-colors hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            @click="copyOverlayUrl(sess.session_id)"
                        >
                            <span aria-live="polite">
                                {{
                                    copiedSessionId === sess.session_id
                                        ? t`コピーしました`
                                        : t`URL をコピー`
                                }}
                            </span>
                        </button>
                        <button
                            type="button"
                            :aria-pressed="revealedSessionId === sess.session_id"
                            class="cursor-pointer border border-(--pub-rule) px-2.5 py-1.5 text-[12px] text-(--pub-ink-muted) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            @click="toggleReveal(sess.session_id)"
                        >
                            {{ revealedSessionId === sess.session_id ? t`隠す` : t`表示` }}
                        </button>
                    </div>
                </div>
                <p v-else class="mt-2.5 text-[12px] text-(--pub-ink-muted)">
                    {{
                        t`セキュリティ保護のため発行済み URL は再表示できません。URL を忘れた場合は「URL を再発行」を押してください。`
                    }}
                </p>

                <div class="mt-3.5 flex flex-wrap gap-x-6 gap-y-2 text-[13px]">
                    <label class="inline-flex cursor-pointer items-center gap-2">
                        <input
                            type="checkbox"
                            :checked="sess.caption_enabled"
                            :disabled="busy"
                            class="h-4 w-4 accent-(--pub-ink)"
                            @change="handleFlagChange($event, 'caption', sess)"
                        />
                        <span>{{ t`画面に読み上げ字幕を表示` }}</span>
                    </label>
                    <label class="inline-flex cursor-pointer items-center gap-2">
                        <input
                            type="checkbox"
                            :checked="sess.credit_badge_enabled"
                            :disabled="busy"
                            class="h-4 w-4 accent-(--pub-ink)"
                            @change="handleFlagChange($event, 'credit', sess)"
                        />
                        <span>{{ t`OBS 画面に音声クレジット表記を表示` }}</span>
                    </label>
                </div>
            </li>
        </ul>
    </section>
</template>
