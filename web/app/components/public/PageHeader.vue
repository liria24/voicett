<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { PublicLocale } from "~~/shared/constants/i18n";

const props = withDefaults(
    defineProps<{
        actionHref?: string;
        actionLabel?: string;
        actionExternal?: boolean;
    }>(),
    {
        actionHref: "/invite",
        actionLabel: undefined,
        actionExternal: true,
    },
);

const { locale, setLocale } = useLocale();
const switching = ref(false);

const localeOptions: readonly { code: PublicLocale; label: string; fullName: string }[] = [
    { code: "en", label: "en", fullName: "English" },
    { code: "ja", label: "ja", fullName: "日本語" },
];

const resolvedActionLabel = computed(() => props.actionLabel ?? t`Invite bot`);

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
    <header class="flex items-center justify-between gap-4">
        <a
            href="/uptime"
            class="inline-flex min-h-6 min-w-0 items-center gap-2.5 text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-(--pub-ring)"
        >
            <span
                class="inline-flex h-6 w-6 shrink-0 items-center justify-center overflow-hidden rounded-sm border border-(--pub-rule) bg-white"
                aria-hidden="true"
            >
                <BrandIcon size="xs" />
            </span>
            <span class="text-[16px] font-semibold leading-none tracking-[-0.04em]">voicett</span>
        </a>

        <nav :aria-label="t`Primary`" class="flex shrink-0 items-center gap-5 text-[13px]">
            <div role="group" :aria-label="t`Language`" class="inline-flex items-center gap-1">
                <template v-for="(opt, index) in localeOptions" :key="opt.code">
                    <span v-if="index > 0" class="select-none text-(--pub-rule)" aria-hidden="true">
                        /
                    </span>
                    <button
                        type="button"
                        :lang="opt.code"
                        :title="opt.fullName"
                        :aria-pressed="locale === opt.code"
                        :disabled="switching"
                        class="inline-flex min-h-6 min-w-6 cursor-pointer items-center justify-center px-1 transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        :class="
                            locale === opt.code
                                ? 'font-semibold text-(--pub-ink)'
                                : 'text-(--pub-ink-muted) hover:text-(--pub-ink)'
                        "
                        @click="selectLocale(opt.code)"
                    >
                        <span
                            class="border-b-[1.5px] pb-0.5"
                            :class="
                                locale === opt.code
                                    ? 'border-(--pub-rule-strong)'
                                    : 'border-transparent'
                            "
                        >
                            {{ opt.label }}
                        </span>
                        <span class="sr-only"> {{ opt.fullName }}</span>
                    </button>
                </template>
            </div>

            <a
                :href="props.actionHref"
                class="group inline-flex min-h-6 items-center gap-1 font-medium text-(--pub-ink) transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
            >
                <span
                    class="border-b border-(--pub-rule) pb-0.5 transition-colors duration-150 group-hover:border-(--pub-rule-strong)"
                >
                    {{ resolvedActionLabel }}
                </span>
                <span v-if="props.actionExternal" aria-hidden="true">↗</span>
            </a>
        </nav>
    </header>
</template>
