<script setup lang="ts">
import type { ChangelogCategory } from "~~/shared/types/voicett";
import {
    extractChangelogLeadParagraph,
    normalizeChangelogVersion,
} from "~~/shared/utils/changelog-text";
import { countCodePoints, truncateCodePoints } from "~~/shared/utils/text";

import type { InlineSwitchOption } from "~/components/InlineSwitch.vue";

type PreviewSurface = "web" | "join" | "announce" | "github";

const props = withDefaults(
    defineProps<{
        categories: ChangelogCategory[];
        version: string;
        notifyOnJoin: boolean;
        titleJa: string;
        bodyJa: string;
        titleEn: string;
        bodyEn: string;
        gitFromRef?: string;
        gitToSha?: string;
    }>(),
    {
        gitFromRef: "",
        gitToSha: "",
    },
);

const surface = ref<PreviewSurface>("web");
const previewLocale = ref<"ja" | "en">("ja");
const joinExpanded = ref(true);
const showTranslatePreview = ref(false);
const fullWebPreviewOpen = ref(false);

const surfaceOptions: readonly InlineSwitchOption<PreviewSurface>[] = [
    { value: "web", label: "Web" },
    { value: "join", label: "/join" },
    { value: "announce", label: "#announce" },
    { value: "github", label: "GitHub" },
];

const hasFullEn = computed(() => props.titleEn.trim().length > 0 && props.bodyEn.trim().length > 0);
const hasAnyEn = computed(() => props.titleEn.trim().length > 0 || props.bodyEn.trim().length > 0);

const localeOptions = computed<readonly InlineSwitchOption<"ja" | "en">[]>(() => [
    { value: "ja", label: "JA" },
    {
        value: "en",
        label: hasFullEn.value ? "EN" : hasAnyEn.value ? "EN (ja)" : "EN",
    },
]);

const normalizedVersion = computed(
    () => normalizeChangelogVersion(props.version) ?? (props.version.trim() || "v1.0.0"),
);

const effectiveCategories = computed<ChangelogCategory[]>(() =>
    props.categories.length > 0 ? props.categories : ["feature"],
);

function categoryDisplayFor(
    category: ChangelogCategory,
    isEn: boolean,
): { emoji: string; label: string; swatch: string } {
    switch (category) {
        case "improvement":
            return { emoji: "⚡", label: isEn ? "Improvement" : "改善", swatch: "#2563eb" };
        case "fix":
            return { emoji: "🛠️", label: isEn ? "Fix" : "修正", swatch: "#d97706" };
        case "announcement":
            return { emoji: "📢", label: isEn ? "Announcement" : "お知らせ", swatch: "#525252" };
        default:
            return { emoji: "✨", label: isEn ? "Feature" : "新機能", swatch: "#00995e" };
    }
}

const primaryCategory = computed(() =>
    categoryDisplayFor(effectiveCategories.value[0] ?? "feature", previewLocale.value === "en"),
);

const categoriesLine = computed(() =>
    effectiveCategories.value
        .map((c) => categoryDisplayFor(c, previewLocale.value === "en").label)
        .join(" / "),
);

const categoriesLineJa = computed(() =>
    effectiveCategories.value.map((c) => categoryDisplayFor(c, false).label).join(" / "),
);

const categoriesLineEn = computed(() =>
    effectiveCategories.value.map((c) => categoryDisplayFor(c, true).label).join(" / "),
);

const leadJa = computed(() => extractChangelogLeadParagraph(props.bodyJa));
const leadEn = computed(() => extractChangelogLeadParagraph(props.bodyEn));

const displayTitle = computed(() => {
    if (previewLocale.value === "en") {
        const base = props.titleEn.trim() || props.titleJa.trim();
        if (!base) {
            return "Untitled update";
        }
        return hasFullEn.value ? base : `${base} (JA)`;
    }
    return props.titleJa.trim() || "タイトル未入力";
});

const webPreviewTitle = computed(() => {
    if (previewLocale.value === "en") {
        return props.titleEn.trim() || props.titleJa.trim() || "Untitled draft";
    }
    return props.titleJa.trim() || "タイトル未入力のドラフト";
});

const webPreviewBody = computed(() => {
    if (previewLocale.value === "en") {
        return (
            props.bodyEn.trim() ||
            props.bodyJa.trim() ||
            "Draft release notes will render here using the exact public /changelog layout."
        );
    }
    return (
        props.bodyJa.trim() ||
        "エディタに入力した本文がここに公開ページ（/changelog）と同じスタイルで表示されます。"
    );
});

const webFallbackNote = computed(
    () => previewLocale.value === "en" && (!props.titleEn.trim() || !props.bodyEn.trim()),
);

const activeLeadRaw = computed(() =>
    previewLocale.value === "en" ? leadEn.value || leadJa.value : leadJa.value,
);

const displayLead = computed(() => {
    if (!activeLeadRaw.value) {
        return previewLocale.value === "en"
            ? "The opening paragraph of release notes appears here inside /join."
            : "リリース本文の最初の段落が /join の折りたたみ内に自動表示されます。";
    }
    return truncateCodePoints(activeLeadRaw.value, 180);
});

const activeLeadLen = computed(() => countCodePoints(activeLeadRaw.value));
const leadClampedInJoin = computed(() => activeLeadLen.value > 180);

const collapsibleLabel = computed(() =>
    previewLocale.value === "en" ? "New update available" : "新しいアップデートがあります",
);

const collapsibleDesc = computed(() => {
    const headline = `${normalizedVersion.value} ${displayTitle.value}`.trim();
    return truncateCodePoints(headline, 100);
});

const previewUtcDate = useState<string>("voicett-discord-preview-utc-day", () =>
    new Date().toISOString().slice(0, 10),
);

const todayLabel = computed(() => {
    const isoDate = previewUtcDate.value;
    return previewLocale.value === "en" ? isoDate : isoDate.replaceAll("-", "/");
});

const announceExcerptJa = computed(() => {
    const trimmed = props.bodyJa.trim();
    if (!trimmed) {
        return "リリース本文を入力すると #announcements 向けカードのプレビューが表示されます。";
    }
    return truncateCodePoints(trimmed, 420);
});

const announceExcerptEn = computed(() => {
    const trimmed = props.bodyEn.trim() || props.bodyJa.trim();
    if (!trimmed) {
        return "Add English release notes to preview the ephemeral translation card.";
    }
    return truncateCodePoints(trimmed, 420);
});

const githubBodyPreview = computed(() => {
    const sections: string[] = [];
    if (props.bodyEn.trim()) {
        sections.push(truncateCodePoints(props.bodyEn.trim(), 480));
    }
    if (props.bodyJa.trim()) {
        sections.push(`## 日本語\n\n${truncateCodePoints(props.bodyJa.trim(), 480)}`);
    }
    if (sections.length === 0) {
        return "Write release notes to preview the GitHub Release body.";
    }
    return sections.join("\n\n---\n\n");
});

const commitShortSha = computed(() => (props.gitToSha.trim() || "main").slice(0, 7));
</script>

<template>
    <AdminCard title="Delivery preview" micro-subtitle="4 surfaces">
        <div class="space-y-3.5">
            <div class="flex flex-wrap items-baseline justify-between gap-2">
                <InlineSwitch
                    v-model="surface"
                    :options="surfaceOptions"
                    label="Delivery preview surface"
                />
                <InlineSwitch
                    v-if="surface === 'web' || surface === 'join'"
                    v-model="previewLocale"
                    :options="localeOptions"
                    label="Preview locale"
                    mono
                />
            </div>

            <!-- Surface 1: Public Web /changelog (liry24.com-inspired editorial style + Full-Page Preview) -->
            <template v-if="surface === 'web'">
                <div
                    class="flex items-center justify-between gap-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                >
                    <span class="font-mono">/changelog#{{ normalizedVersion }}</span>
                    <UButton
                        type="button"
                        color="neutral"
                        variant="outline"
                        size="xs"
                        icon="i-ph-arrows-out-simple"
                        label="Full-page preview"
                        @click="fullWebPreviewOpen = true"
                    />
                </div>

                <div
                    class="voicett-public rounded-md border border-(--pub-rule) px-4 py-4 text-[13px]/6"
                >
                    <div class="flex flex-wrap items-baseline justify-between gap-2">
                        <div class="flex items-center gap-2">
                            <span class="font-semibold text-(--pub-ink)">
                                {{ normalizedVersion }}
                            </span>
                            <span
                                class="border border-(--pub-warn) px-1.5 py-px text-[10.5px]/4 text-(--pub-warn-text)"
                            >
                                Draft
                            </span>
                        </div>
                        <time class="text-[12px]/4 text-(--pub-ink-muted)">{{ todayLabel }}</time>
                    </div>

                    <div class="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-[12px]/4">
                        <span
                            v-for="cat in effectiveCategories"
                            :key="cat"
                            class="inline-flex items-center gap-1.5 font-medium text-(--pub-ink)"
                        >
                            <span
                                class="inline-block size-1.5"
                                :style="{
                                    backgroundColor: categoryDisplayFor(cat, previewLocale === 'en')
                                        .swatch,
                                }"
                            />
                            {{ categoryDisplayFor(cat, previewLocale === "en").label }}
                        </span>
                    </div>

                    <h3 class="mt-3 text-[16px]/6 font-medium tracking-[-0.02em] text-(--pub-ink)">
                        {{ webPreviewTitle }}
                    </h3>
                    <p v-if="webFallbackNote" class="mt-1 text-[11.5px]/4 text-(--pub-ink-muted)">
                        Showing Japanese copy (English translation not yet added).
                    </p>
                    <div class="voicett-public-markdown mt-3 text-[12.5px]/6">
                        <ClientOnly>
                            <AdminFeedbackMarkdown :content="webPreviewBody" />
                            <template #fallback>
                                <p class="whitespace-pre-line">{{ webPreviewBody }}</p>
                            </template>
                        </ClientOnly>
                    </div>
                </div>
            </template>

            <!-- Surface 2: Authentic Discord Visual Refresh /join Collapsible -->
            <template v-else-if="surface === 'join'">
                <div
                    class="flex items-center justify-between gap-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                >
                    <span>
                        {{
                            props.notifyOnJoin
                                ? "Discord Visual Refresh · /join"
                                : "Hidden from /join (Web & menu only)"
                        }}
                    </span>
                    <button
                        type="button"
                        class="cursor-pointer font-medium text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                        @click="joinExpanded = !joinExpanded"
                    >
                        {{ joinExpanded ? "Collapse" : "Expand" }}
                    </button>
                </div>

                <div class="dc-frame">
                    <div class="dc-reply-row">
                        <span class="dc-reply-spine" aria-hidden="true" />
                        <span class="dc-mini-avatar">V</span>
                        <span class="font-medium text-(--dc-text-subtle)">owner</span>
                        <span>used</span>
                        <span class="dc-cmd-pill">/join</span>
                    </div>

                    <div class="dc-msg-row">
                        <img src="/icon-96.webp" alt="" class="dc-avatar" width="36" height="36" />
                        <div class="min-w-0 flex-1">
                            <div class="dc-msg-head">
                                <span class="dc-username">voicett</span>
                                <span class="dc-app-badge">✓ APP</span>
                                <span class="dc-timestamp">Today</span>
                            </div>

                            <div class="dc-container mt-1.5">
                                <p class="text-[14px]/5 font-semibold text-(--dc-text-strong)">
                                    {{
                                        previewLocale === "en"
                                            ? "Joined voice channel"
                                            : "ボイスチャンネルに参加しました"
                                    }}
                                </p>
                                <p class="mt-0.5 text-[12.5px]/4.5 text-(--dc-text-muted)">
                                    {{
                                        previewLocale === "en"
                                            ? "Reading #general · Volume 100% · Speed 1.0x"
                                            : "#一般 を読み上げ中 · 音量 100% · 速度 1.0x"
                                    }}
                                </p>
                                <div class="mt-2.5 flex flex-wrap gap-1.5">
                                    <span class="dc-btn">
                                        {{ previewLocale === "en" ? "Voice" : "声の設定" }}
                                    </span>
                                    <span class="dc-btn">
                                        {{ previewLocale === "en" ? "Skip" : "スキップ" }}
                                    </span>
                                    <span class="dc-btn">
                                        {{ previewLocale === "en" ? "Leave" : "退出" }}
                                    </span>
                                </div>

                                <div class="dc-divider" />

                                <div :class="{ 'opacity-45': !props.notifyOnJoin }">
                                    <button
                                        type="button"
                                        class="flex w-full cursor-pointer items-start justify-between gap-2 text-left text-(--dc-text-strong)"
                                        @click="joinExpanded = !joinExpanded"
                                    >
                                        <div class="min-w-0">
                                            <p class="text-[13px]/4.5 font-semibold">
                                                {{ collapsibleLabel }}
                                            </p>
                                            <p
                                                class="mt-0.5 truncate text-[12px]/4 text-(--dc-text-muted)"
                                            >
                                                {{ collapsibleDesc }}
                                            </p>
                                        </div>
                                        <UIcon
                                            name="i-ph-caret-down"
                                            class="mt-0.5 size-3.5 shrink-0 text-(--dc-text-muted) transition-transform duration-150"
                                            :class="joinExpanded ? 'rotate-0' : '-rotate-90'"
                                        />
                                    </button>

                                    <div v-if="joinExpanded">
                                        <div class="dc-divider" />
                                        <p class="text-[13px]/5 text-(--dc-text-strong)">
                                            <span>{{ primaryCategory.emoji }} </span>
                                            <strong class="font-semibold">{{
                                                displayTitle
                                            }}</strong>
                                            <span class="ms-1 text-[12px]/4 text-(--dc-text-muted)">
                                                ({{ categoriesLine }} ·
                                                <code class="dc-inline-code">
                                                    {{ normalizedVersion }}
                                                </code>
                                                · {{ todayLabel }})
                                            </span>
                                        </p>
                                        <p
                                            class="mt-1.5 text-[13px]/5 whitespace-pre-line text-(--dc-text-default)"
                                        >
                                            {{ displayLead }}
                                        </p>
                                        <div class="mt-2.5 flex flex-wrap gap-1.5">
                                            <span class="dc-btn">
                                                {{
                                                    previewLocale === "en"
                                                        ? "Past updates"
                                                        : "過去の更新を見る"
                                                }}
                                            </span>
                                            <span class="dc-btn">
                                                {{
                                                    previewLocale === "en"
                                                        ? "View on Web ↗"
                                                        : "Web で詳しく見る ↗"
                                                }}
                                            </span>
                                        </div>
                                    </div>
                                </div>
                            </div>
                        </div>
                    </div>
                </div>

                <p
                    v-if="leadClampedInJoin"
                    class="text-[12px]/4 text-amber-700 dark:text-amber-400"
                >
                    Extracted {{ previewLocale.toUpperCase() }} lead is {{ activeLeadLen }} chars.
                    Discord /join truncates lead lines at 180 chars (full notes still show on
                    /changelog).
                </p>
            </template>

            <!-- Surface 3: Authentic Discord Visual Refresh #announcements -->
            <template v-else-if="surface === 'announce'">
                <p class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    Discord Visual Refresh · #announcements (auto-crossposted)
                </p>

                <div class="dc-frame">
                    <div class="dc-msg-row">
                        <img src="/icon-96.webp" alt="" class="dc-avatar" width="36" height="36" />
                        <div class="min-w-0 flex-1">
                            <div class="dc-msg-head">
                                <span class="dc-username">voicett</span>
                                <span class="dc-app-badge">✓ APP</span>
                                <span class="dc-timestamp">Today</span>
                            </div>

                            <div class="dc-container dc-container-accent mt-1.5">
                                <p class="text-[14px]/5 font-semibold text-(--dc-text-strong)">
                                    {{ primaryCategory.emoji }}
                                    <code class="dc-inline-code">{{ normalizedVersion }}</code>
                                    {{ props.titleJa.trim() || "タイトル未入力" }}
                                </p>
                                <p class="mt-0.5 text-[12px]/4 text-(--dc-text-muted)">
                                    {{ categoriesLineJa }} · {{ todayLabel }}
                                </p>
                                <p
                                    class="mt-2 whitespace-pre-line text-[12.5px]/5 text-(--dc-text-default)"
                                >
                                    {{ announceExcerptJa }}
                                </p>
                                <p class="mt-2 text-[12px]/4 text-(--dc-text-muted)">
                                    詳細:
                                    <span class="font-mono text-(--dc-link)">
                                        /changelog#{{ normalizedVersion }}
                                    </span>
                                </p>
                                <div class="dc-divider" />
                                <div class="flex flex-wrap gap-1.5">
                                    <button
                                        type="button"
                                        class="dc-btn"
                                        :class="showTranslatePreview ? 'dc-btn-primary' : ''"
                                        @click="showTranslatePreview = !showTranslatePreview"
                                    >
                                        🌐 Translate
                                    </button>
                                    <span class="dc-btn">Web で詳しく見る ↗</span>
                                </div>
                            </div>
                        </div>
                    </div>

                    <div v-if="showTranslatePreview" class="dc-ephemeral mt-3">
                        <div class="dc-msg-row">
                            <img
                                src="/icon-96.webp"
                                alt=""
                                class="dc-avatar size-7!"
                                width="28"
                                height="28"
                            />
                            <div class="min-w-0 flex-1">
                                <div class="dc-msg-head">
                                    <span class="dc-username text-[13px]!">voicett</span>
                                    <span class="dc-app-badge">✓ APP</span>
                                    <span class="dc-timestamp">Today</span>
                                </div>
                                <p class="mt-1 text-[13px]/5 font-semibold text-(--dc-text-strong)">
                                    <code class="dc-inline-code">{{ normalizedVersion }}</code>
                                    {{
                                        props.titleEn.trim() ||
                                        props.titleJa.trim() ||
                                        "Untitled release"
                                    }}
                                </p>
                                <p class="mt-0.5 text-[11.5px]/4 text-(--dc-text-muted)">
                                    {{ categoriesLineEn }}
                                </p>
                                <p
                                    class="mt-1.5 whitespace-pre-line text-[12.5px]/5 text-(--dc-text-default)"
                                >
                                    {{ announceExcerptEn }}
                                </p>
                                <p
                                    class="mt-2 flex items-center gap-1.5 text-[11px]/4 text-(--dc-text-muted)"
                                >
                                    <UIcon name="i-ph-eye" class="size-3.5" />
                                    <span>Only you can see this</span>
                                    <span>·</span>
                                    <button
                                        type="button"
                                        class="cursor-pointer text-(--dc-link) hover:underline"
                                        @click="showTranslatePreview = false"
                                    >
                                        Dismiss message
                                    </button>
                                </p>
                            </div>
                        </div>
                    </div>
                </div>

                <p class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    Click <strong>🌐 Translate</strong> inside the card to preview the ephemeral
                    English reply.
                </p>
            </template>

            <!-- Surface 4: Authentic GitHub Primer Release -->
            <template v-else>
                <div
                    class="flex items-center justify-between gap-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                >
                    <span>GitHub Releases · liria24/voicett</span>
                    <code class="font-mono">{{ normalizedVersion }}</code>
                </div>

                <div class="gh-frame">
                    <div class="gh-header">
                        <div class="flex flex-wrap items-center gap-2">
                            <span class="gh-release-title">
                                {{ normalizedVersion }} ·
                                {{
                                    props.titleEn.trim() || props.titleJa.trim() || "Release title"
                                }}
                            </span>
                            <span class="gh-latest-pill">Latest</span>
                        </div>
                        <div class="gh-meta-row">
                            <span class="inline-flex items-center gap-1.5">
                                <span class="gh-mini-avatar">V</span>
                                <strong class="font-semibold text-(--gh-fg-default)"
                                    >voicett</strong
                                >
                                <span>released this just now</span>
                            </span>
                            <span class="inline-flex items-center gap-1 font-mono">
                                <UIcon name="i-ph-tag" class="size-3.5" />
                                <span>{{ normalizedVersion }}</span>
                            </span>
                            <span class="inline-flex items-center gap-1 font-mono">
                                <UIcon name="i-ph-git-commit" class="size-3.5" />
                                <span>{{ commitShortSha }}</span>
                            </span>
                        </div>
                    </div>

                    <div class="gh-body">
                        <div class="gh-markdown-body">
                            <ClientOnly>
                                <AdminFeedbackMarkdown :content="githubBodyPreview" />
                                <template #fallback>
                                    <p class="whitespace-pre-line">{{ githubBodyPreview }}</p>
                                </template>
                            </ClientOnly>
                            <p v-if="props.gitFromRef" class="mt-3 text-[12.5px]/5">
                                <strong>Full Changelog</strong>:
                                <span class="font-mono text-(--gh-fg-accent)">
                                    {{ props.gitFromRef }}...{{ normalizedVersion }}
                                </span>
                            </p>
                        </div>
                    </div>
                </div>

                <p class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    English leads on GitHub Releases, followed by Japanese notes and compare link.
                </p>
            </template>
        </div>

        <!-- Full-Page liry24.com-inspired Draft Public /changelog Preview Modal -->
        <UModal
            v-model:open="fullWebPreviewOpen"
            fullscreen
            :title="`Public /changelog draft preview (${normalizedVersion})`"
        >
            <template #content>
                <div class="voicett-public flex h-full flex-col overflow-hidden">
                    <div
                        role="status"
                        class="flex shrink-0 flex-wrap items-center justify-between gap-3 border-b border-(--pub-warn) bg-amber-500/10 px-5 py-2.5 font-sans text-[13px]/5 text-(--pub-ink)"
                    >
                        <div class="flex min-w-0 items-center gap-2.5">
                            <span class="size-2 shrink-0 rounded-full bg-(--pub-warn)" />
                            <span class="truncate font-medium">
                                Draft preview active — showing unpublished
                                <code class="font-mono font-semibold">{{ normalizedVersion }}</code>
                                on <code class="font-mono">/changelog</code>.
                            </span>
                        </div>
                        <div class="flex items-center gap-3">
                            <InlineSwitch
                                v-model="previewLocale"
                                :options="localeOptions"
                                label="Full preview locale"
                                mono
                            />
                            <UButton
                                type="button"
                                color="primary"
                                variant="solid"
                                size="xs"
                                label="Exit preview"
                                @click="fullWebPreviewOpen = false"
                            />
                        </div>
                    </div>

                    <div class="flex-1 overflow-y-auto">
                        <div class="mx-auto w-full max-w-205 px-6 py-8 sm:py-12">
                            <header class="flex flex-wrap items-center justify-between gap-4">
                                <span class="inline-flex items-center gap-2.5 text-(--pub-ink)">
                                    <span
                                        class="inline-flex size-6 items-center justify-center overflow-hidden rounded-[3px] border border-(--pub-rule) bg-white"
                                    >
                                        <img src="/icon-96.webp" alt="" width="20" height="20" />
                                    </span>
                                    <span class="text-[16px] font-semibold tracking-[-0.04em]">
                                        voicett
                                    </span>
                                </span>
                                <nav class="flex items-center gap-5 text-[13px]">
                                    <span class="text-(--pub-ink-muted)">
                                        {{ previewLocale === "en" ? "Status" : "稼働状況" }}
                                    </span>
                                    <span
                                        class="border-b-[1.5px] border-(--pub-rule-strong) pb-0.5 font-semibold text-(--pub-ink)"
                                    >
                                        {{ previewLocale === "en" ? "Changelog" : "更新履歴" }}
                                    </span>
                                </nav>
                            </header>

                            <section class="py-10">
                                <h1
                                    class="text-[28px]/9 font-medium tracking-[-0.04em] text-(--pub-ink) sm:text-[36px]/11"
                                >
                                    {{ previewLocale === "en" ? "Changelog" : "更新履歴" }}
                                </h1>
                                <p class="mt-3 max-w-[54ch] text-[14.5px]/7 text-(--pub-ink-muted)">
                                    {{
                                        previewLocale === "en"
                                            ? "New features, improvements, and fixes for voicett."
                                            : "voicett の新機能・改善・不具合修正をお届けします。"
                                    }}
                                </p>
                            </section>

                            <article
                                class="grid grid-cols-1 gap-4 border-t border-(--pub-rule) py-7 sm:grid-cols-[168px_minmax(0,1fr)] sm:gap-8"
                            >
                                <div
                                    class="flex flex-wrap items-baseline gap-x-3 gap-y-1.5 sm:flex-col"
                                >
                                    <div class="flex items-center gap-2">
                                        <span class="text-[14px]/5 font-semibold text-(--pub-ink)">
                                            {{ normalizedVersion }}
                                        </span>
                                        <span
                                            class="border border-(--pub-warn) px-1.5 py-px text-[11px]/4 text-(--pub-warn-text)"
                                        >
                                            Draft
                                        </span>
                                    </div>
                                    <time class="text-[13px]/5 text-(--pub-ink-muted)">
                                        {{ todayLabel }}
                                    </time>
                                    <div
                                        class="flex flex-wrap items-center gap-x-3 gap-y-1 pt-0.5 text-[13px]"
                                    >
                                        <span
                                            v-for="cat in effectiveCategories"
                                            :key="cat"
                                            class="inline-flex items-center gap-1.5 font-medium text-(--pub-ink)"
                                        >
                                            <span
                                                class="inline-block size-1.5"
                                                :style="{
                                                    backgroundColor: categoryDisplayFor(
                                                        cat,
                                                        previewLocale === 'en',
                                                    ).swatch,
                                                }"
                                            />
                                            {{
                                                categoryDisplayFor(cat, previewLocale === "en")
                                                    .label
                                            }}
                                        </span>
                                    </div>
                                </div>

                                <div class="min-w-0">
                                    <h2
                                        class="text-[18px]/6 font-medium tracking-[-0.02em] text-(--pub-ink)"
                                    >
                                        {{ webPreviewTitle }}
                                    </h2>
                                    <p
                                        v-if="webFallbackNote"
                                        class="mt-1.5 text-[12px]/4 text-(--pub-ink-muted)"
                                    >
                                        Showing Japanese copy (English translation not yet added).
                                    </p>
                                    <div class="voicett-public-markdown mt-3.5">
                                        <ClientOnly>
                                            <AdminFeedbackMarkdown :content="webPreviewBody" />
                                            <template #fallback>
                                                <p class="whitespace-pre-line">
                                                    {{ webPreviewBody }}
                                                </p>
                                            </template>
                                        </ClientOnly>
                                    </div>
                                </div>
                            </article>
                        </div>
                    </div>
                </div>
            </template>
        </UModal>
    </AdminCard>
</template>

<style scoped>
/* Authentic Discord Visual Refresh palette (Light & Dark) */
.dc-frame {
    --dc-bg: #ffffff;
    --dc-container-bg: #f3f3f4;
    --dc-border: hsla(240, 4%, 60.8%, 0.278);
    --dc-divider: hsla(240, 4%, 60.8%, 0.2);
    --dc-text-strong: #28282d;
    --dc-text-default: #2e2e34;
    --dc-text-subtle: #595a63;
    --dc-text-muted: #6c6d76;
    --dc-link: #006dd4;
    --dc-code-bg: #ebecef;
    --dc-btn-bg: hsla(240, 4%, 60.8%, 0.122);
    --dc-btn-hover: hsla(240, 4%, 60.8%, 0.2);
    --dc-btn-border: hsla(240, 4%, 60.8%, 0.2);
    --dc-btn-text: #28282d;
    --dc-brand: #5865f2;
    --dc-brand-hover: #4452bb;
    --dc-cmd-bg: rgba(88, 101, 242, 0.14);
    --dc-cmd-fg: #4752c4;
    --dc-ephemeral-bg: rgba(88, 101, 242, 0.06);
    font-family:
        "gg sans", "Noto Sans JP", "Noto Sans", "Hiragino Sans", "Helvetica Neue", Helvetica, Arial,
        sans-serif;
    border-radius: 10px;
    border: 1px solid var(--dc-border);
    background: var(--dc-bg);
    color: var(--dc-text-default);
    padding: 14px 14px 15px;
    overflow: hidden;
}

@media (prefers-color-scheme: dark) {
    .dc-frame {
        --dc-bg: #1a1a1e;
        --dc-container-bg: #242429;
        --dc-border: hsla(240, 4%, 60.8%, 0.2);
        --dc-divider: hsla(240, 4%, 60.8%, 0.122);
        --dc-text-strong: #fbfbfb;
        --dc-text-default: #efeff1;
        --dc-text-subtle: #abacb2;
        --dc-text-muted: #96979e;
        --dc-link: #4d96ee;
        --dc-code-bg: #121214;
        --dc-btn-bg: hsla(240, 4%, 60.8%, 0.122);
        --dc-btn-hover: hsla(240, 4%, 60.8%, 0.161);
        --dc-btn-border: hsla(240, 4%, 60.8%, 0.08);
        --dc-btn-text: #efeff1;
        --dc-cmd-bg: rgba(88, 101, 242, 0.22);
        --dc-cmd-fg: #c9cdfb;
        --dc-ephemeral-bg: rgba(88, 101, 242, 0.08);
    }
}

.dc-reply-row {
    position: relative;
    display: flex;
    align-items: center;
    gap: 5px;
    padding-inline-start: 44px;
    margin-bottom: 5px;
    font-size: 12px;
    line-height: 16px;
    color: var(--dc-text-muted);
}

.dc-reply-spine {
    position: absolute;
    left: 17px;
    top: 8px;
    inline-size: 21px;
    block-size: 11px;
    border-top: 2px solid var(--dc-border);
    border-left: 2px solid var(--dc-border);
    border-top-left-radius: 6px;
}

.dc-mini-avatar {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    inline-size: 16px;
    block-size: 16px;
    border-radius: 999px;
    background: var(--dc-brand);
    color: #ffffff;
    font-size: 9.5px;
    font-weight: 700;
    flex-shrink: 0;
}

.dc-cmd-pill {
    display: inline-flex;
    align-items: center;
    padding: 0 5px;
    border-radius: 4px;
    background: var(--dc-cmd-bg);
    color: var(--dc-cmd-fg);
    font-size: 12px;
    font-weight: 500;
    line-height: 17px;
}

.dc-msg-row {
    display: flex;
    align-items: flex-start;
    gap: 12px;
}

.dc-avatar {
    inline-size: 36px;
    block-size: 36px;
    border-radius: 999px;
    object-fit: cover;
    flex-shrink: 0;
    margin-top: 1px;
    background: #ffffff;
}

.dc-msg-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 5px;
    line-height: 18px;
}

.dc-username {
    font-size: 14px;
    font-weight: 600;
    color: var(--dc-text-strong);
}

.dc-app-badge {
    display: inline-flex;
    align-items: center;
    gap: 2px;
    height: 15px;
    padding: 0 4px;
    border-radius: 4px;
    background: var(--dc-brand);
    color: #ffffff;
    font-size: 10px;
    font-weight: 600;
    letter-spacing: 0.02em;
    line-height: 15px;
}

.dc-timestamp {
    font-size: 11.5px;
    color: var(--dc-text-muted);
    margin-inline-start: 2px;
}

.dc-container {
    border-radius: 8px;
    border: 1px solid var(--dc-border);
    background: var(--dc-container-bg);
    padding: 12px 14px;
}

.dc-container-accent {
    border-inline-start: 3.5px solid var(--dc-brand);
}

.dc-divider {
    height: 1px;
    background: var(--dc-divider);
    margin-block: 10px;
}

.dc-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 5px;
    min-height: 28px;
    padding: 4px 11px;
    border-radius: 8px;
    border: 1px solid var(--dc-btn-border);
    background: var(--dc-btn-bg);
    color: var(--dc-btn-text);
    font-family: inherit;
    font-size: 12.5px;
    font-weight: 500;
    line-height: 16px;
    user-select: none;
    transition: background-color 120ms ease;
}

button.dc-btn {
    cursor: pointer;
}

button.dc-btn:hover {
    background: var(--dc-btn-hover);
}

.dc-btn-primary {
    background: var(--dc-brand);
    border-color: transparent;
    color: #ffffff;
}

button.dc-btn-primary:hover {
    background: var(--dc-brand-hover);
}

.dc-inline-code {
    font-family: "Geist Mono", ui-monospace, Consolas, monospace;
    font-size: 11.5px;
    padding: 1px 4px;
    border-radius: 4px;
    background: var(--dc-code-bg);
    border: 1px solid var(--dc-divider);
    color: var(--dc-text-strong);
}

.dc-ephemeral {
    border-left: 2px solid var(--dc-brand);
    background: var(--dc-ephemeral-bg);
    border-radius: 0 8px 8px 0;
    padding: 10px 12px;
}

/* Authentic GitHub Primer Releases palette (Light & Dark) */
.gh-frame {
    --gh-bg-default: #ffffff;
    --gh-bg-muted: #f6f8fa;
    --gh-bg-neutral-muted: #818b981f;
    --gh-border-default: #d1d9e0;
    --gh-border-muted: #d1d9e0b3;
    --gh-border-success: #1a7f37;
    --gh-fg-default: #1f2328;
    --gh-fg-muted: #59636e;
    --gh-fg-accent: #0969da;
    --gh-fg-success: #1a7f37;
    font-family:
        -apple-system, BlinkMacSystemFont, "Segoe UI", "Noto Sans", "Noto Sans JP", Helvetica,
        Arial, sans-serif;
    border-radius: 6px;
    border: 1px solid var(--gh-border-default);
    background: var(--gh-bg-default);
    color: var(--gh-fg-default);
    overflow: hidden;
}

@media (prefers-color-scheme: dark) {
    .gh-frame {
        --gh-bg-default: #0d1117;
        --gh-bg-muted: #151b23;
        --gh-bg-neutral-muted: #656c7633;
        --gh-border-default: #3d444d;
        --gh-border-muted: #3d444db3;
        --gh-border-success: #238636;
        --gh-fg-default: #f0f6fc;
        --gh-fg-muted: #9198a1;
        --gh-fg-accent: #4493f8;
        --gh-fg-success: #3fb950;
    }
}

.gh-header {
    padding: 12px 14px;
    border-bottom: 1px solid var(--gh-border-muted);
    background: var(--gh-bg-muted);
}

.gh-release-title {
    font-size: 15px;
    font-weight: 600;
    line-height: 1.3;
    color: var(--gh-fg-default);
    letter-spacing: -0.01em;
}

.gh-latest-pill {
    display: inline-flex;
    align-items: center;
    padding: 0 7px;
    border-radius: 999px;
    border: 1px solid var(--gh-border-success);
    color: var(--gh-fg-success);
    font-size: 11px;
    font-weight: 500;
    line-height: 18px;
}

.gh-meta-row {
    margin-top: 6px;
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
    font-size: 12px;
    line-height: 18px;
    color: var(--gh-fg-muted);
}

.gh-mini-avatar {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    inline-size: 18px;
    block-size: 18px;
    border-radius: 999px;
    background: var(--gh-bg-neutral-muted);
    border: 1px solid var(--gh-border-default);
    color: var(--gh-fg-default);
    font-size: 10px;
    font-weight: 600;
}

.gh-body {
    padding: 14px;
}

.gh-markdown-body {
    font-size: 13px;
    line-height: 1.55;
    color: var(--gh-fg-default);
    word-wrap: break-word;
}
</style>
