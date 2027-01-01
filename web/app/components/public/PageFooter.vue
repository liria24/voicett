<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { PublicLocale } from "~~/shared/constants/i18n";

const props = defineProps<{
    activePage?: "uptime" | "changelog" | "live" | "terms" | "privacy";
}>();

const { locale, setLocale } = useLocale();
const switching = ref(false);

const localeOptions: readonly { code: PublicLocale; label: string; fullName: string }[] = [
    { code: "ja", label: "ja", fullName: "日本語" },
    { code: "en", label: "en", fullName: "English" },
];

const footerLinks = computed(
    () =>
        [
            { id: "uptime" as const, href: "/uptime", label: t`稼働状況` },
            { id: "changelog" as const, href: "/changelog", label: t`更新履歴` },
            { id: "terms" as const, href: "/terms", label: t`利用規約` },
            { id: "privacy" as const, href: "/privacy", label: t`プライバシーポリシー` },
        ] as const,
);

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
    <footer
        class="mt-10 flex flex-wrap items-center justify-between gap-x-6 gap-y-2.5 border-t border-(--pub-rule) pt-4 text-[13px] text-(--pub-ink-muted)"
    >
        <span>voicett</span>

        <div class="flex flex-wrap items-center gap-x-5 gap-y-1.5">
            <nav :aria-label="t`フッター`" class="flex flex-wrap items-baseline gap-x-5 gap-y-1.5">
                <slot name="links" />
                <a
                    v-for="item in footerLinks"
                    :key="item.id"
                    :href="item.href"
                    :aria-current="props.activePage === item.id ? 'page' : undefined"
                    class="border-b pb-0.5 transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    :class="
                        props.activePage === item.id
                            ? 'border-(--pub-rule-strong) font-medium text-(--pub-ink)'
                            : 'border-transparent hover:border-(--pub-rule-strong) hover:text-(--pub-ink)'
                    "
                >
                    {{ item.label }}
                </a>
            </nav>

            <div role="group" :aria-label="t`言語`" class="inline-flex items-center gap-1">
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
        </div>
    </footer>
</template>
