<script setup lang="ts">
import { t } from "vite-hub/i18n";
import { buildObsOverlayFragmentUrl } from "~~/shared/types/live";
import type { LiveSession } from "~~/shared/types/live";

const props = defineProps<{
    sessions: LiveSession[];
    transientTokens: Record<string, string>;
    busy: boolean;
}>();

const emit = defineEmits<{
    create: [];
    rotate: [sessionId: string];
    toggleCaption: [sessionId: string, enabled: boolean];
    toggleCreditBadge: [sessionId: string, enabled: boolean];
}>();

const copiedSessionId = ref<string | null>(null);
const revealedSessionId = ref<string | null>(null);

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
    },
);

onBeforeUnmount(() => {
    clearCopyTimer();
    revealedSessionId.value = null;
});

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

function rotateImmediately(sessionId: string): void {
    if (props.busy) {
        return;
    }
    revealedSessionId.value = null;
    emit("rotate", sessionId);
}

function handleFlagChange(event: Event, kind: "caption" | "credit", sess: LiveSession): void {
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
        <h2
            id="live-obs-heading"
            tabindex="-1"
            class="text-[16px] font-semibold tracking-[-0.02em] text-(--pub-ink) focus:outline-none"
        >
            {{ t`OBS ブラウザソース` }}
        </h2>
        <p class="mt-1.5 max-w-[65ch] text-[13px] leading-[1.65] text-(--pub-ink-muted)">
            {{
                t`発行された URL を OBS の「ブラウザ」ソースへ貼り付けるだけで音声が再生されます。`
            }}
        </p>

        <div
            v-if="sessions.length === 0"
            class="mt-5 flex flex-wrap items-center justify-between gap-3 border-t border-(--pub-rule) pt-5 text-[14px] text-(--pub-ink-muted)"
        >
            <span>{{ t`OBS ブラウザソース URL が未発行です。` }}</span>
            <button
                type="button"
                :disabled="busy"
                class="inline-flex h-9 cursor-pointer items-center border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-4 text-[13px] font-medium text-(--pub-cta-ink) transition-colors duration-150 hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                @click="emit('create')"
            >
                {{ t`OBS URL を発行` }}
            </button>
        </div>

        <ul v-else class="mt-5 divide-y divide-(--pub-rule)">
            <li v-for="sess in sessions" :key="sess.session_id" class="py-4 first:pt-0 last:pb-0">
                <div v-if="transientTokens[sess.session_id]">
                    <p class="text-[13px] text-(--pub-ink-muted)">
                        {{ t`OBS ブラウザソース URL（この画面を離れると再表示できません）` }}
                    </p>
                    <div class="mt-2 flex flex-wrap items-stretch gap-2">
                        <div
                            class="flex min-w-55 flex-1 items-center border border-(--pub-rule) focus-within:outline-2 focus-within:outline-offset-2 focus-within:outline-(--pub-ring)"
                        >
                            <input
                                type="text"
                                readonly
                                autocomplete="off"
                                spellcheck="false"
                                :aria-label="t`OBS ブラウザソース URL`"
                                :value="
                                    revealedSessionId === sess.session_id
                                        ? overlayUrlFor(sess.session_id)
                                        : 'https://…/overlay/v1#token=••••••••••••••••'
                                "
                                class="h-9 min-w-0 flex-1 bg-transparent px-3 text-[13px] text-(--pub-ink) focus:outline-none"
                            />
                            <button
                                type="button"
                                :aria-pressed="revealedSessionId === sess.session_id"
                                :aria-label="
                                    revealedSessionId === sess.session_id
                                        ? t`URL を隠す`
                                        : t`URL を表示`
                                "
                                :title="
                                    revealedSessionId === sess.session_id
                                        ? t`URL を隠す`
                                        : t`URL を表示`
                                "
                                class="inline-flex h-9 w-9 shrink-0 cursor-pointer items-center justify-center text-(--pub-ink-muted) transition-colors duration-150 hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-(--pub-ring)"
                                @click="toggleReveal(sess.session_id)"
                            >
                                <UIcon
                                    :name="
                                        revealedSessionId === sess.session_id
                                            ? 'i-ph-eye-slash'
                                            : 'i-ph-eye'
                                    "
                                    class="size-4"
                                    aria-hidden="true"
                                />
                            </button>
                        </div>

                        <button
                            type="button"
                            :aria-label="
                                copiedSessionId === sess.session_id
                                    ? t`コピーしました`
                                    : t`URL をコピー`
                            "
                            :title="
                                copiedSessionId === sess.session_id
                                    ? t`コピーしました`
                                    : t`URL をコピー`
                            "
                            class="inline-flex h-9.5 w-9.5 shrink-0 cursor-pointer items-center justify-center border border-(--pub-cta-bg) bg-(--pub-cta-bg) text-(--pub-cta-ink) transition-colors duration-150 hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            @click="copyOverlayUrl(sess.session_id)"
                        >
                            <UIcon
                                :name="
                                    copiedSessionId === sess.session_id ? 'i-ph-check' : 'i-ph-copy'
                                "
                                class="size-4"
                                aria-hidden="true"
                            />
                            <span class="sr-only" aria-live="polite">
                                {{ copiedSessionId === sess.session_id ? t`コピーしました` : "" }}
                            </span>
                        </button>

                        <button
                            type="button"
                            :disabled="busy"
                            class="inline-flex h-9.5 cursor-pointer items-center border border-(--pub-rule-strong) px-3.5 text-[13px] font-medium text-(--pub-ink) transition-colors duration-150 hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                            @click="rotateImmediately(sess.session_id)"
                        >
                            {{ t`URL を再発行` }}
                        </button>
                    </div>
                </div>

                <div v-else class="flex flex-wrap items-center justify-between gap-3">
                    <p class="text-[13px] leading-[1.6] text-(--pub-ink-muted)">
                        {{
                            t`セキュリティ保護のため発行済み URL は再表示できません。URL を忘れた場合は再発行してください。`
                        }}
                    </p>
                    <button
                        type="button"
                        :disabled="busy"
                        class="inline-flex h-9 cursor-pointer items-center border border-(--pub-rule-strong) px-3.5 text-[13px] font-medium text-(--pub-ink) transition-colors duration-150 hover:bg-(--pub-rule)/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                        @click="rotateImmediately(sess.session_id)"
                    >
                        {{ t`URL を再発行` }}
                    </button>
                </div>

                <div class="mt-4 flex flex-wrap gap-x-6 gap-y-2.5 text-[14px]">
                    <label class="inline-flex cursor-pointer items-center gap-2">
                        <input
                            type="checkbox"
                            :checked="sess.caption_enabled"
                            :disabled="busy"
                            class="size-4 accent-(--pub-ink)"
                            @change="handleFlagChange($event, 'caption', sess)"
                        />
                        <span>{{ t`画面に読み上げ字幕を表示` }}</span>
                    </label>
                    <label class="inline-flex cursor-pointer items-center gap-2">
                        <input
                            type="checkbox"
                            :checked="sess.credit_badge_enabled"
                            :disabled="busy"
                            class="size-4 accent-(--pub-ink)"
                            @change="handleFlagChange($event, 'credit', sess)"
                        />
                        <span>{{ t`OBS 画面に音声クレジット表記を表示` }}</span>
                    </label>
                </div>
            </li>
        </ul>
    </section>
</template>
