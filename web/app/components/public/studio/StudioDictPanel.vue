<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { StudioDictEntry } from "~~/shared/types/studio";

const props = defineProps<{
    entries: StudioDictEntry[];
    busy: boolean;
    resetCounter: number;
}>();

const emit = defineEmits<{
    add: [payload: { pattern: string; replacement: string; is_regex: boolean; priority: number }];
    remove: [entryId: number];
}>();

const pattern = ref("");
const replacement = ref("");
const isRegex = ref(false);
const priority = ref(100);

// Clear inputs strictly after parent confirms the dictionary save succeeded (M-3).
watch(
    () => props.resetCounter,
    () => {
        pattern.value = "";
        replacement.value = "";
        isRegex.value = false;
        priority.value = 100;
    },
);

function submitEntry(): void {
    const trimmed = pattern.value.trim();
    if (!trimmed) {
        return;
    }
    emit("add", {
        pattern: trimmed,
        replacement: replacement.value.trim(),
        is_regex: isRegex.value,
        priority: Math.trunc(Number(priority.value) || 0),
    });
}
</script>

<template>
    <section class="border-t border-(--pub-rule) pt-8">
        <div class="flex flex-wrap items-baseline justify-between gap-2">
            <h2 class="text-[16px] font-semibold tracking-[-0.02em] text-(--pub-ink)">
                {{ t`読み上げ辞書` }}
            </h2>
            <span class="text-[12px] text-(--pub-ink-muted)">
                {{ t`固有名詞や略語の読み方を登録できます（最大 200 件）` }}
            </span>
        </div>

        <form
            class="mt-4 grid gap-3 sm:grid-cols-[1fr_1fr_auto_auto]"
            @submit.prevent="submitEntry"
        >
            <label class="block text-[12px]">
                <span class="block text-(--pub-ink-muted)">{{ t`単語・パターン` }}</span>
                <input
                    v-model="pattern"
                    type="text"
                    required
                    maxlength="128"
                    :placeholder="t`例: gg`"
                    class="mt-1 w-full border border-(--pub-rule) bg-transparent px-3 py-1.5 text-[13px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                />
            </label>

            <label class="block text-[12px]">
                <span class="block text-(--pub-ink-muted)">{{
                    t`読み方（空欄で読み飛ばし）`
                }}</span>
                <input
                    v-model="replacement"
                    type="text"
                    maxlength="128"
                    :placeholder="t`例: じーじー`"
                    class="mt-1 w-full border border-(--pub-rule) bg-transparent px-3 py-1.5 text-[13px] text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                />
            </label>

            <label class="flex cursor-pointer items-end gap-2 pb-2 text-[12px]">
                <input v-model="isRegex" type="checkbox" class="h-4 w-4 accent-(--pub-ink)" />
                <span>{{ t`パターン一致` }}</span>
            </label>

            <div class="flex items-end">
                <button
                    type="submit"
                    :disabled="busy || !pattern.trim()"
                    class="w-full cursor-pointer border border-(--pub-cta-bg) bg-(--pub-cta-bg) px-4 py-1.5 text-[13px] font-medium text-(--pub-cta-ink) transition-colors hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring) disabled:cursor-not-allowed disabled:opacity-60"
                >
                    {{ t`登録` }}
                </button>
            </div>
        </form>

        <div v-if="entries.length === 0" class="mt-4 text-[13px] text-(--pub-ink-muted)">
            {{ t`登録された辞書項目はありません。` }}
        </div>

        <ul v-else class="mt-4 divide-y divide-(--pub-rule) border-y border-(--pub-rule)">
            <li
                v-for="entry in entries"
                :key="entry.entry_id"
                class="flex flex-wrap items-center justify-between gap-3 py-2.5 text-[13px]"
            >
                <div class="min-w-0 flex-1">
                    <span class="font-medium text-(--pub-ink)">{{ entry.pattern }}</span>
                    <span class="mx-2 text-(--pub-ink-muted)" aria-hidden="true">→</span>
                    <span class="text-(--pub-ink)">
                        {{ entry.replacement || t`（読み飛ばし）` }}
                    </span>
                    <span
                        v-if="entry.is_regex"
                        class="ml-2 border border-(--pub-rule) px-1.5 py-0.5 text-[11px] text-(--pub-ink-muted)"
                    >
                        {{ t`パターン` }}
                    </span>
                </div>
                <button
                    type="button"
                    :disabled="busy"
                    class="cursor-pointer border border-(--pub-rule) px-2.5 py-1 text-[12px] text-(--pub-ink-muted) transition-colors hover:border-(--pub-err) hover:text-(--pub-err-text) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    @click="emit('remove', entry.entry_id)"
                >
                    {{ t`削除` }}
                </button>
            </li>
        </ul>
    </section>
</template>
