<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { ChangelogCategory, PublicChangelogResponse } from "~~/shared/types/voicett";

definePageMeta({
    auth: false,
});

const { locale } = useLocale();
const isPreview = useState<boolean>("voicett-preview-mode", () =>
    import.meta.server ? useRequestEvent()?.res.headers.get("x-voicett-preview") === "1" : false,
);

const atomHref = computed(() =>
    locale.value.toLowerCase().startsWith("en") ? "/changelog.en.xml" : "/changelog.xml",
);

useHead({
    title: () => t`更新履歴 - voicett`,
    htmlAttrs: {
        lang: () => locale.value,
    },
    meta: [
        {
            name: "description",
            content: () =>
                t`Discord読み上げBot「voicett」の新機能・改善・不具合修正のお知らせ一覧です。`,
        },
        {
            name: "robots",
            content: () => (isPreview.value ? "noindex, nofollow" : "index, follow"),
        },
    ],
    link: [
        {
            rel: "alternate",
            type: "application/atom+xml",
            href: "/changelog.xml",
            hreflang: "ja",
            title: "voicett 更新履歴 (Atom)",
        },
        {
            rel: "alternate",
            type: "application/atom+xml",
            href: "/changelog.en.xml",
            hreflang: "en",
            title: "voicett Changelog (Atom)",
        },
    ],
});

const { data: currentData, status: fetchStatus } = await useFetch<PublicChangelogResponse>(
    "/api/public/changelog",
    {
        key: "public-changelog",
    },
);

if (import.meta.server) {
    const cacheControl = useResponseHeader("Cache-Control");
    const cdnCacheControl = useResponseHeader("CDN-Cache-Control");
    const vary = useResponseHeader("Vary");
    vary.value = "Accept-Language, Cookie";
    if (!currentData.value || (currentData.value.stale && currentData.value.items.length === 0)) {
        cacheControl.value = "no-store";
        cdnCacheControl.value = "no-store";
    } else if (currentData.value.stale) {
        cacheControl.value = "public, max-age=30, s-maxage=60, stale-while-revalidate=120";
        cdnCacheControl.value = "public, max-age=60, stale-while-revalidate=120";
    } else {
        cacheControl.value = "public, max-age=60, s-maxage=300, stale-while-revalidate=600";
        cdnCacheControl.value = "public, max-age=300, stale-while-revalidate=600";
    }
}

type CategoryFilter = "all" | ChangelogCategory;

const selectedCategory = ref<CategoryFilter>("all");

const categoryOptions = computed<readonly { id: CategoryFilter; label: string }[]>(() => [
    { id: "all", label: t`すべて` },
    { id: "feature", label: t`新機能` },
    { id: "improvement", label: t`改善` },
    { id: "fix", label: t`修正` },
    { id: "announcement", label: t`お知らせ` },
]);

const allItems = computed(() => currentData.value?.items ?? []);
const isUnavailable = computed(
    () =>
        allItems.value.length === 0 &&
        (fetchStatus.value === "error" || currentData.value?.stale === true),
);

const filteredItems = computed(() => {
    if (selectedCategory.value === "all") {
        return allItems.value;
    }
    return allItems.value.filter((item) =>
        item.categories.includes(selectedCategory.value as ChangelogCategory),
    );
});
</script>

<template>
    <div class="voicett-public min-h-dvh px-4 py-6 sm:px-8 sm:py-8">
        <div
            class="mx-auto flex min-h-[calc(100dvh-3rem)] w-full max-w-205 flex-col justify-between sm:min-h-[calc(100dvh-4rem)]"
        >
            <PublicPageHeader
                active-page="changelog"
                action-href="/invite"
                :action-label="t`Botを招待`"
            />

            <main class="flex flex-1 flex-col">
                <section class="pt-12 pb-8 sm:pt-16 sm:pb-10">
                    <h1
                        class="text-[clamp(1.75rem,4.6vw,2.625rem)] font-medium leading-[1.18] tracking-[-0.04em] text-(--pub-ink)"
                    >
                        {{ t`更新履歴` }}
                    </h1>

                    <p
                        class="mt-3.5 max-w-[54ch] text-[15px] leading-[1.65] text-(--pub-ink-muted)"
                    >
                        {{ t`voicett の新機能・改善・不具合修正をお届けします。` }}
                    </p>

                    <div
                        v-if="allItems.length > 0"
                        role="group"
                        :aria-label="t`カテゴリで絞り込み`"
                        class="mt-6 flex flex-wrap items-center gap-x-4 gap-y-2 text-[13px]"
                    >
                        <button
                            v-for="opt in categoryOptions"
                            :key="opt.id"
                            type="button"
                            :aria-pressed="selectedCategory === opt.id"
                            class="inline-flex min-h-6 cursor-pointer items-center transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            :class="
                                selectedCategory === opt.id
                                    ? 'font-semibold text-(--pub-ink)'
                                    : 'text-(--pub-ink-muted) hover:text-(--pub-ink)'
                            "
                            @click="selectedCategory = opt.id"
                        >
                            <span
                                class="border-b-[1.5px] pb-0.5"
                                :class="
                                    selectedCategory === opt.id
                                        ? 'border-(--pub-rule-strong)'
                                        : 'border-transparent'
                                "
                            >
                                {{ opt.label }}
                            </span>
                        </button>
                    </div>

                    <p
                        v-if="currentData?.stale && allItems.length > 0"
                        role="status"
                        class="mt-4 inline-flex items-center gap-2 text-[13px] text-(--pub-warn-text)"
                    >
                        <span
                            class="inline-block size-2 shrink-0 bg-(--pub-warn)"
                            aria-hidden="true"
                        />
                        <span>
                            {{
                                t`最新データの取得に時間がかかっています。直近に取得した履歴を表示しています。`
                            }}
                        </span>
                    </p>
                </section>

                <section
                    :aria-label="t`更新履歴の一覧`"
                    class="flex-1 border-t border-(--pub-rule)"
                >
                    <div
                        v-if="fetchStatus === 'pending' && allItems.length === 0"
                        class="py-10 text-[14px] text-(--pub-ink-muted)"
                    >
                        {{ t`更新履歴を読み込んでいます…` }}
                    </div>

                    <div
                        v-else-if="isUnavailable"
                        role="status"
                        class="py-12 text-[14px] leading-[1.7] text-(--pub-ink-muted)"
                    >
                        <p class="font-medium text-(--pub-ink)">
                            {{ t`更新履歴を読み込めませんでした` }}
                        </p>
                        <p class="mt-2 max-w-[52ch]">
                            {{
                                t`現在データを取得できません。しばらくしてから再読み込みしてください。`
                            }}
                        </p>
                    </div>

                    <div
                        v-else-if="allItems.length === 0"
                        class="py-12 text-[14px] leading-[1.7] text-(--pub-ink-muted)"
                    >
                        <p class="font-medium text-(--pub-ink)">
                            {{ t`まだ公開された更新履歴はありません` }}
                        </p>
                        <p class="mt-2 max-w-[52ch]">
                            {{ t`新機能や改善のお知らせをこちらに掲載していきます。` }}
                        </p>
                    </div>

                    <div
                        v-else-if="filteredItems.length === 0"
                        class="py-10 text-[14px] text-(--pub-ink-muted)"
                    >
                        {{ t`該当するカテゴリの更新履歴はありません。` }}
                    </div>

                    <div v-else class="divide-y divide-(--pub-rule)">
                        <PublicChangelogEntryRow
                            v-for="item in filteredItems"
                            :key="item.id"
                            :entry="item"
                            :locale="locale"
                        />
                    </div>
                </section>

                <footer
                    class="mt-10 flex flex-wrap items-baseline justify-between gap-4 border-t border-(--pub-rule) pt-4 text-[13px] text-(--pub-ink-muted)"
                >
                    <span>voicett</span>
                    <div class="flex items-baseline gap-5">
                        <a
                            :href="atomHref"
                            type="application/atom+xml"
                            class="border-b border-transparent pb-0.5 transition-colors duration-150 hover:border-(--pub-rule-strong) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        >
                            Atom
                        </a>
                        <a
                            href="/uptime"
                            class="border-b border-transparent pb-0.5 transition-colors duration-150 hover:border-(--pub-rule-strong) hover:text-(--pub-ink) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        >
                            {{ t`稼働状況を見る` }}
                        </a>
                    </div>
                </footer>
            </main>
        </div>
    </div>
</template>
