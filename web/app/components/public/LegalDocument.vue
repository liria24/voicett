<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { LegalDocumentContent } from "~~/shared/content/legal";

const props = defineProps<{
    doc: LegalDocumentContent;
    locale: string;
    activePage: "terms" | "privacy";
}>();

const isEnglish = computed(() => props.locale.toLowerCase().startsWith("en"));
const pageHeading = computed(() =>
    props.activePage === "terms" ? t`利用規約` : t`プライバシーポリシー`,
);
</script>

<template>
    <div class="voicett-public min-h-dvh px-4 py-6 sm:px-8 sm:py-8">
        <div
            class="mx-auto flex min-h-[calc(100dvh-3rem)] w-full max-w-205 flex-col justify-between sm:min-h-[calc(100dvh-4rem)]"
        >
            <PublicPageHeader :active-page="activePage" />

            <main class="flex flex-1 flex-col">
                <section class="pt-12 pb-8 sm:pt-16 sm:pb-10">
                    <h1
                        class="text-[clamp(1.75rem,4.6vw,2.625rem)] font-medium leading-[1.18] tracking-[-0.04em] text-(--pub-ink)"
                    >
                        {{ pageHeading }}
                    </h1>

                    <p
                        v-if="isEnglish"
                        role="status"
                        class="mt-4 max-w-[66ch] border-s-2 border-(--pub-warn) ps-3.5 text-[13px] leading-[1.7] text-(--pub-ink-muted)"
                    >
                        {{ t`英語版はまだ翻訳が用意されていないため、日本語版を表示しています。` }}
                    </p>

                    <div :lang="isEnglish ? 'ja' : undefined">
                        <p
                            class="mt-4 max-w-[66ch] text-[14px] leading-[1.8] text-(--pub-ink-muted) sm:text-[15px]"
                        >
                            {{ doc.preamble }}
                        </p>

                        <p class="mt-5 text-[12px] text-(--pub-ink-muted)">
                            最終更新日:
                            <span class="text-(--pub-ink)">{{ doc.lastUpdatedDate }}</span>
                        </p>
                    </div>
                </section>

                <article
                    :lang="isEnglish ? 'ja' : undefined"
                    class="flex-1 divide-y divide-(--pub-rule) border-t border-(--pub-rule)"
                >
                    <section
                        v-for="article in doc.articles"
                        :id="article.id"
                        :key="article.id"
                        :aria-labelledby="`heading-${article.id}`"
                        class="scroll-mt-8 py-7 sm:py-8"
                    >
                        <h2
                            :id="`heading-${article.id}`"
                            class="text-[16px] font-semibold leading-[1.45] tracking-[-0.02em] text-(--pub-ink) sm:text-[17px]"
                        >
                            {{ article.heading }}
                        </h2>

                        <p
                            v-if="article.intro"
                            class="mt-3 max-w-[68ch] text-[14px] leading-[1.8] text-(--pub-ink-muted)"
                        >
                            {{ article.intro }}
                        </p>

                        <ol
                            v-if="article.clauses && article.clauses.length > 0"
                            class="mt-3 max-w-[68ch] space-y-3 text-[14px] leading-[1.8] text-(--pub-ink-muted)"
                            :class="
                                article.clauses.length > 1 ? 'list-decimal ps-5' : 'list-none ps-0'
                            "
                        >
                            <li v-for="(clause, idx) in article.clauses" :key="idx">
                                <p>{{ clause.text }}</p>
                                <ul
                                    v-if="clause.subItems && clause.subItems.length > 0"
                                    class="mt-2 list-disc space-y-1.5 ps-5 text-[14px] leading-[1.75]"
                                >
                                    <li v-for="(sub, subIdx) in clause.subItems" :key="subIdx">
                                        {{ sub }}
                                    </li>
                                </ul>
                            </li>
                        </ol>

                        <ul
                            v-if="article.bullets && article.bullets.length > 0"
                            class="mt-3 max-w-[68ch] list-disc space-y-2 ps-5 text-[14px] leading-[1.75] text-(--pub-ink-muted)"
                        >
                            <li v-for="(bullet, idx) in article.bullets" :key="idx">
                                {{ bullet }}
                            </li>
                        </ul>

                        <div
                            v-for="table in article.tables ?? []"
                            :key="table.id"
                            tabindex="0"
                            role="region"
                            :aria-labelledby="`table-caption-${table.id}`"
                            class="mt-5 overflow-x-auto border border-(--pub-rule) focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                        >
                            <table
                                class="w-full min-w-140 border-collapse text-left text-[13px] leading-[1.65]"
                            >
                                <caption :id="`table-caption-${table.id}`" class="sr-only">
                                    {{ table.caption }}
                                </caption>
                                <thead>
                                    <tr
                                        class="border-b border-(--pub-rule) text-[12px] font-semibold text-(--pub-ink)"
                                    >
                                        <th
                                            v-for="col in table.columns"
                                            :key="col"
                                            scope="col"
                                            class="px-3.5 py-2.5"
                                        >
                                            {{ col }}
                                        </th>
                                    </tr>
                                </thead>
                                <tbody class="divide-y divide-(--pub-rule) text-(--pub-ink-muted)">
                                    <tr v-for="(row, rowIdx) in table.rows" :key="rowIdx">
                                        <th
                                            scope="row"
                                            class="px-3.5 py-2.5 align-top font-medium text-(--pub-ink)"
                                        >
                                            {{ row[0] }}
                                        </th>
                                        <td
                                            v-for="(cell, cellIdx) in row.slice(1)"
                                            :key="cellIdx"
                                            class="px-3.5 py-2.5 align-top"
                                        >
                                            {{ cell }}
                                        </td>
                                    </tr>
                                </tbody>
                            </table>
                        </div>

                        <p
                            v-if="article.note"
                            class="mt-4 max-w-[66ch] border-s-2 border-(--pub-rule-strong) ps-4 text-[13px] leading-[1.75] text-(--pub-ink-muted)"
                        >
                            {{ article.note }}
                        </p>

                        <div
                            v-if="article.links && article.links.length > 0"
                            class="mt-4 flex flex-wrap items-center gap-x-5 gap-y-2 text-[13px]"
                        >
                            <a
                                v-for="link in article.links"
                                :key="link.href"
                                :href="link.href"
                                :target="link.external ? '_blank' : undefined"
                                :rel="link.external ? 'noopener noreferrer' : undefined"
                                class="inline-flex items-center gap-1 border-b border-(--pub-rule-strong) pb-0.5 font-medium text-(--pub-ink) transition-opacity hover:opacity-80 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
                            >
                                <span>{{ link.label }}</span>
                                <span v-if="link.external" aria-hidden="true">↗</span>
                            </a>
                        </div>
                    </section>

                    <div class="pt-6 text-right text-[13px] text-(--pub-ink-muted)">
                        {{ doc.closingText }}
                    </div>
                </article>
            </main>

            <PublicPageFooter :active-page="activePage" />
        </div>
    </div>
</template>
