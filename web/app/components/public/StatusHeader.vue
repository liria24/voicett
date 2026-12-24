<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { PublicLocale } from "~~/shared/constants/i18n";

const { locale, setLocale } = useLocale();
const switching = ref(false);

const localeOptions: readonly { code: PublicLocale; label: string }[] = [
    { code: "en", label: "English" },
    { code: "ja", label: "日本語" },
];

async function selectLocale(next: PublicLocale): Promise<void> {
    if (locale.value === next || switching.value) {
        return;
    }
    switching.value = true;
    try {
        const [err] = await setLocale(next);
        if (err) {
            return;
        }
    } finally {
        switching.value = false;
    }
}
</script>

<template>
    <header
        class="sticky top-0 z-30 border-b border-(--pub-border) bg-(--pub-canvas)/85 backdrop-blur-md"
    >
        <div class="mx-auto flex h-16 max-w-4xl items-center justify-between gap-4 px-4 sm:px-6">
            <div class="flex min-w-0 items-center gap-2.5">
                <BrandIcon size="sm" />
                <span class="text-[17px] font-semibold tracking-[-0.02em] text-(--pub-ink)">
                    voicett
                </span>
                <span
                    class="hidden text-[14px] text-(--pub-ink-muted) sm:inline"
                    aria-hidden="true"
                >
                    /
                </span>
                <span class="hidden text-[14px] font-medium text-(--pub-ink-muted) sm:inline">
                    {{ t`Status` }}
                </span>
            </div>

            <div class="flex shrink-0 items-center gap-3">
                <div
                    role="group"
                    :aria-label="t`Language`"
                    class="inline-flex items-center rounded-lg border border-(--pub-border) bg-(--pub-surface-subtle) p-0.5"
                >
                    <button
                        v-for="opt in localeOptions"
                        :key="opt.code"
                        type="button"
                        :lang="opt.code"
                        :aria-pressed="locale === opt.code"
                        :disabled="switching"
                        class="cursor-pointer rounded-md px-2.5 py-1 text-[13px] font-medium transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        :class="
                            locale === opt.code
                                ? 'bg-(--pub-surface) text-(--pub-ink) shadow-xs'
                                : 'text-(--pub-ink-muted) hover:text-(--pub-ink)'
                        "
                        @click="selectLocale(opt.code)"
                    >
                        {{ opt.label }}
                    </button>
                </div>

                <a
                    href="/invite"
                    class="inline-flex h-9 items-center gap-1.5 rounded-lg bg-(--pub-accent) px-3.5 text-[14px] font-medium text-(--pub-accent-ink) transition-colors duration-150 hover:bg-(--pub-accent-hover) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                >
                    <span>{{ t`Invite bot` }}</span>
                    <UIcon name="i-ph-arrow-up-right" class="h-4 w-4 shrink-0" aria-hidden="true" />
                </a>
            </div>
        </div>
    </header>
</template>
