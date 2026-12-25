<script setup lang="ts">
import { t } from "vite-hub/i18n";

import type { NuxtError } from "#app";

const props = defineProps<{
    error: NuxtError;
}>();

const { locale } = useLocale();

const statusCode = computed(() => props.error.status ?? props.error.statusCode ?? 500);
const isNotFound = computed(() => statusCode.value === 404);

const heading = computed(() =>
    isNotFound.value ? t`ページが見つかりません` : t`エラーが発生しました`,
);

const description = computed(() =>
    isNotFound.value
        ? t`お探しのページは存在しないか、移動した可能性があります。`
        : t`ページの読み込み中に問題が発生しました。しばらくしてからもう一度お試しください。`,
);

useHead({
    title: () => `${statusCode.value} - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
    },
    meta: [{ name: "robots", content: "noindex, nofollow" }],
});
</script>

<template>
    <div class="voicett-public min-h-dvh px-4 py-6 sm:px-8 sm:py-8">
        <div
            class="mx-auto flex min-h-[calc(100dvh-3rem)] w-full max-w-205 flex-col justify-between sm:min-h-[calc(100dvh-4rem)]"
        >
            <PublicPageHeader action-href="/invite" :action-label="t`Botを招待`" />

            <main class="flex flex-1 flex-col justify-between">
                <section class="my-auto py-12 sm:py-16">
                    <h1
                        class="text-[clamp(1.75rem,4.6vw,2.625rem)] font-medium leading-[1.18] tracking-[-0.04em] text-(--pub-ink)"
                    >
                        {{ heading }}
                    </h1>
                    <p
                        class="mt-3.5 max-w-[52ch] text-[15px] leading-[1.65] text-(--pub-ink-muted)"
                    >
                        {{ description }}
                    </p>

                    <div class="mt-6.5 flex flex-wrap items-center gap-5">
                        <a
                            href="/uptime"
                            class="inline-flex h-10.5 items-center justify-center bg-(--pub-cta-bg) px-5 text-[14px] font-medium text-(--pub-cta-ink) transition-colors duration-150 hover:bg-(--pub-cta-hover) focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-(--pub-ring)"
                        >
                            {{ t`稼働状況を見る` }}
                        </a>

                        <a
                            href="/invite"
                            class="group inline-flex min-h-6 items-center gap-1 text-[14px] text-(--pub-ink-muted) transition-colors duration-150 hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        >
                            <span
                                class="border-b border-(--pub-rule) pb-0.5 transition-colors duration-150 group-hover:border-(--pub-rule-strong)"
                            >
                                {{ t`Botを招待` }}
                            </span>
                            <span aria-hidden="true">↗</span>
                        </a>
                    </div>
                </section>

                <footer
                    class="flex items-baseline justify-between border-t border-(--pub-rule) pt-4 text-[13px] tabular-nums text-(--pub-ink-muted)"
                >
                    <span>voicett</span>
                    <span>{{ statusCode }}</span>
                </footer>
            </main>
        </div>
    </div>
</template>
