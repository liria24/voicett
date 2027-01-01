<script setup lang="ts">
import { t } from "vite-hub/i18n";

const props = withDefaults(
    defineProps<{
        activePage?: "uptime" | "changelog" | "live" | "terms" | "privacy";
        actionHref?: string;
        actionLabel?: string;
        actionExternal?: boolean;
    }>(),
    {
        activePage: undefined,
        actionHref: "/invite",
        actionLabel: undefined,
        actionExternal: true,
    },
);

const resolvedActionLabel = computed(() => props.actionLabel ?? t`Botを招待`);

const pageLinks = computed(
    () =>
        [
            { id: "uptime" as const, href: "/uptime", label: t`稼働状況` },
            { id: "changelog" as const, href: "/changelog", label: t`更新履歴` },
        ] as const,
);
</script>

<template>
    <header class="flex flex-wrap items-center justify-between gap-x-4 gap-y-2.5">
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

        <nav
            :aria-label="t`メイン`"
            class="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-[13px] sm:gap-x-5"
        >
            <div class="inline-flex items-center gap-3.5 sm:gap-4">
                <a
                    v-for="item in pageLinks"
                    :key="item.id"
                    :href="item.href"
                    :aria-current="props.activePage === item.id ? 'page' : undefined"
                    class="inline-flex min-h-6 items-center transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                    :class="
                        props.activePage === item.id
                            ? 'font-semibold text-(--pub-ink)'
                            : 'text-(--pub-ink-muted) hover:text-(--pub-ink)'
                    "
                >
                    <span
                        class="border-b-[1.5px] pb-0.5"
                        :class="
                            props.activePage === item.id
                                ? 'border-(--pub-rule-strong)'
                                : 'border-transparent'
                        "
                    >
                        {{ item.label }}
                    </span>
                </a>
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
