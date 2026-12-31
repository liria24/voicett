<script setup lang="ts">
import { t } from "vite-hub/i18n";

const props = defineProps<{
    activePage?: "uptime" | "changelog" | "live" | "terms" | "privacy";
}>();

const footerLinks = computed(
    () =>
        [
            { id: "uptime" as const, href: "/uptime", label: t`稼働状況` },
            { id: "changelog" as const, href: "/changelog", label: t`更新履歴` },
            { id: "terms" as const, href: "/terms", label: t`利用規約` },
            { id: "privacy" as const, href: "/privacy", label: t`プライバシーポリシー` },
        ] as const,
);
</script>

<template>
    <footer
        class="mt-10 flex flex-wrap items-baseline justify-between gap-x-6 gap-y-2.5 border-t border-(--pub-rule) pt-4 text-[13px] text-(--pub-ink-muted)"
    >
        <span>voicett</span>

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
    </footer>
</template>
