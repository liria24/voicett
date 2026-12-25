<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { ChangelogCategory, PublicChangelogEntry } from "~~/shared/types/voicett";
import {
    parseChangelogBlocks,
    resolveLocalizedChangelogContent,
} from "~~/shared/utils/changelog-text";

const props = defineProps<{
    entry: PublicChangelogEntry;
    locale: string;
}>();

const localized = computed(() => resolveLocalizedChangelogContent(props.entry, props.locale));
const summaryBlocks = computed(() => parseChangelogBlocks(localized.value.summary));
const bodyBlocks = computed(() => parseChangelogBlocks(localized.value.body));

const dateFormatters = new Map<string, Intl.DateTimeFormat>();

function getDateFormatter(locale: string): Intl.DateTimeFormat {
    const cached = dateFormatters.get(locale);
    if (cached) {
        return cached;
    }
    const fmt = new Intl.DateTimeFormat(locale, {
        year: "numeric",
        month: "2-digit",
        day: "2-digit",
        timeZone: "UTC",
    });
    dateFormatters.set(locale, fmt);
    return fmt;
}

const formattedDate = computed(() => {
    const ms = Date.parse(props.entry.published_at);
    if (!Number.isFinite(ms)) {
        return "";
    }
    return getDateFormatter(props.locale).format(new Date(ms));
});

const anchorId = computed(() => `entry-${props.entry.slug}`);

function categoryLabel(category: ChangelogCategory): string {
    switch (category) {
        case "feature":
            return t`新機能`;
        case "improvement":
            return t`改善`;
        case "fix":
            return t`修正`;
        case "announcement":
            return t`お知らせ`;
    }
}

function categorySwatchClass(category: ChangelogCategory): string {
    switch (category) {
        case "feature":
            return "bg-(--pub-ok)";
        case "improvement":
            return "bg-(--pub-ink)";
        case "fix":
            return "bg-(--pub-warn)";
        case "announcement":
            return "bg-(--pub-ink-muted)";
    }
}
</script>

<template>
    <article
        :id="anchorId"
        class="grid scroll-mt-8 grid-cols-1 gap-3 py-7 sm:grid-cols-[164px_1fr] sm:gap-8"
    >
        <div class="flex flex-wrap items-center gap-x-3 gap-y-1.5 sm:flex-col sm:items-start">
            <time
                v-if="formattedDate"
                :datetime="props.entry.published_at"
                class="text-[13px] tabular-nums text-(--pub-ink-muted)"
            >
                {{ formattedDate }}
            </time>

            <div class="inline-flex flex-wrap items-center gap-2 text-[12px]">
                <span class="inline-flex items-center gap-1.5 font-medium text-(--pub-ink)">
                    <span
                        class="inline-block h-1.5 w-1.5 shrink-0"
                        :class="categorySwatchClass(props.entry.category)"
                        aria-hidden="true"
                    />
                    <span>{{ categoryLabel(props.entry.category) }}</span>
                </span>

                <span
                    v-if="props.entry.version"
                    class="border border-(--pub-rule) px-1.5 py-0.5 text-[11px] tabular-nums text-(--pub-ink-muted)"
                >
                    {{ props.entry.version }}
                </span>
            </div>
        </div>

        <div class="min-w-0">
            <h2
                :lang="localized.titleFallbackJa ? 'ja' : undefined"
                class="text-[18px] font-medium leading-[1.35] tracking-[-0.02em] text-(--pub-ink)"
            >
                <a
                    :href="`#${anchorId}`"
                    class="group inline-flex items-baseline gap-1.5 focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-(--pub-ring)"
                >
                    <span class="wrap-anywhere">{{ localized.title }}</span>
                    <span
                        class="text-[13px] font-normal text-(--pub-ink-muted) opacity-0 transition-opacity duration-150 group-hover:opacity-100 group-focus-visible:opacity-100"
                        aria-hidden="true"
                    >
                        #
                    </span>
                </a>
            </h2>

            <p v-if="localized.anyFallbackJa" class="mt-1.5 text-[12px] text-(--pub-ink-muted)">
                {{ t`日本語の内容を表示しています` }}
            </p>

            <div
                :lang="localized.summaryFallbackJa ? 'ja' : undefined"
                class="mt-3 space-y-2.5 text-[14px] leading-[1.7] text-(--pub-ink)"
            >
                <template v-for="(block, idx) in summaryBlocks" :key="`s-${idx}`">
                    <p v-if="block.kind === 'paragraph'" class="whitespace-pre-line">
                        {{ block.text }}
                    </p>
                    <ul v-else class="list-disc space-y-1.5 pl-5">
                        <li v-for="(item, itemIdx) in block.items" :key="`si-${itemIdx}`">
                            {{ item }}
                        </li>
                    </ul>
                </template>
            </div>

            <div
                v-if="bodyBlocks.length > 0"
                :lang="localized.bodyFallbackJa ? 'ja' : undefined"
                class="mt-4 space-y-2.5 border-l border-(--pub-rule) pl-4 text-[13.5px] leading-[1.75] text-(--pub-ink-muted)"
            >
                <template v-for="(block, idx) in bodyBlocks" :key="`b-${idx}`">
                    <p v-if="block.kind === 'paragraph'" class="whitespace-pre-line">
                        {{ block.text }}
                    </p>
                    <ul v-else class="list-disc space-y-1.5 pl-5">
                        <li v-for="(item, itemIdx) in block.items" :key="`bi-${itemIdx}`">
                            {{ item }}
                        </li>
                    </ul>
                </template>
            </div>
        </div>
    </article>
</template>
