<script lang="ts">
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
</script>

<script setup lang="ts">
import { t } from "vite-hub/i18n";
import type { ChangelogCategory, PublicChangelogEntry } from "~~/shared/types/voicett";
import { resolveLocalizedChangelogContent } from "~~/shared/utils/changelog-text";

const props = defineProps<{
    entry: PublicChangelogEntry;
    locale: string;
}>();

const localized = computed(() =>
    resolveLocalizedChangelogContent(props.entry, props.locale, { includeLead: false }),
);

const formattedDate = computed(() => {
    const ms = Date.parse(props.entry.published_at);
    if (!Number.isFinite(ms)) {
        return "";
    }
    return getDateFormatter(props.locale).format(new Date(ms));
});

const anchorId = computed(() => props.entry.version || props.entry.slug);
const entryCategories = computed<ChangelogCategory[]>(() =>
    props.entry.categories && props.entry.categories.length > 0
        ? props.entry.categories
        : ["feature"],
);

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
        class="grid scroll-mt-8 grid-cols-1 gap-3 py-8 sm:grid-cols-[164px_1fr] sm:gap-8"
    >
        <div class="flex flex-wrap items-baseline gap-x-3 gap-y-1.5 sm:flex-col sm:items-start">
            <a
                :href="`#${anchorId}`"
                class="text-[14px] font-semibold tabular-nums tracking-[-0.01em] text-(--pub-ink) transition-opacity duration-150 hover:opacity-75 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-(--pub-ring)"
            >
                {{ anchorId }}
            </a>

            <time
                v-if="formattedDate"
                :datetime="props.entry.published_at"
                class="text-[13px] tabular-nums text-(--pub-ink-muted)"
            >
                {{ formattedDate }}
            </time>

            <div class="flex flex-wrap items-center gap-x-3 gap-y-1 text-[13px] sm:pt-0.5">
                <span
                    v-for="cat in entryCategories"
                    :key="cat"
                    class="inline-flex items-center gap-1.5 font-medium text-(--pub-ink)"
                >
                    <span
                        class="inline-block size-1.5 shrink-0"
                        :class="categorySwatchClass(cat)"
                        aria-hidden="true"
                    />
                    <span>{{ categoryLabel(cat) }}</span>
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

            <p v-if="localized.anyFallbackJa" class="mt-1.5 text-[13px] text-(--pub-ink-muted)">
                {{ t`日本語の内容を表示しています` }}
            </p>

            <div
                v-if="
                    localized.body.trim().length > 0 ||
                    (localized.bodyNodes && localized.bodyNodes.length > 0)
                "
                :lang="localized.bodyFallbackJa ? 'ja' : undefined"
                class="mt-3.5"
            >
                <PublicChangelogMarkdown
                    :nodes="localized.bodyNodes"
                    :fallback-text="localized.body"
                />
            </div>
        </div>
    </article>
</template>
