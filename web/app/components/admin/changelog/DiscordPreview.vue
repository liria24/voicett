<script setup lang="ts">
import type { ChangelogCategory } from "~~/shared/types/voicett";
import {
    extractChangelogLeadParagraph,
    normalizeChangelogVersion,
} from "~~/shared/utils/changelog-text";
import { countCodePoints, truncateCodePoints } from "~~/shared/utils/text";

import type { SegmentedOption } from "~/components/SegmentedControl.vue";

type PreviewSurface = "join" | "announce" | "github";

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

const surface = ref<PreviewSurface>("join");
const previewLocale = ref<"ja" | "en">("ja");
const joinExpanded = ref(true);
const showTranslatePreview = ref(false);

const surfaceOptions: readonly SegmentedOption<PreviewSurface>[] = [
    { value: "join", label: "/join" },
    { value: "announce", label: "#announcements" },
    { value: "github", label: "GitHub" },
];

const hasFullEn = computed(() => props.titleEn.trim().length > 0 && props.bodyEn.trim().length > 0);
const hasAnyEn = computed(() => props.titleEn.trim().length > 0 || props.bodyEn.trim().length > 0);

const localeOptions = computed<readonly SegmentedOption<"ja" | "en">[]>(() => [
    { value: "ja", label: "JA" },
    {
        value: "en",
        label: hasFullEn.value ? "EN" : hasAnyEn.value ? "EN (partial)" : "EN",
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
): { emoji: string; label: string } {
    switch (category) {
        case "improvement":
            return { emoji: "⚡", label: isEn ? "Improvement" : "改善" };
        case "fix":
            return { emoji: "🛠️", label: isEn ? "Fix" : "修正" };
        case "announcement":
            return { emoji: "📢", label: isEn ? "Announcement" : "お知らせ" };
        default:
            return { emoji: "✨", label: isEn ? "New Feature" : "新機能" };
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

const todayLabel = computed(() => {
    const now = new Date();
    const y = now.getUTCFullYear();
    const m = String(now.getUTCMonth() + 1).padStart(2, "0");
    const d = String(now.getUTCDate()).padStart(2, "0");
    return previewLocale.value === "en" ? `${y}-${m}-${d}` : `${y}/${m}/${d}`;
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
        sections.push(truncateCodePoints(props.bodyEn.trim(), 360));
    }
    if (props.bodyJa.trim()) {
        sections.push(`## 日本語\n\n${truncateCodePoints(props.bodyJa.trim(), 360)}`);
    }
    if (sections.length === 0) {
        return "Write release notes to preview the GitHub Release body.";
    }
    return sections.join("\n\n---\n\n");
});
</script>

<template>
    <AdminCard title="Delivery preview" micro-subtitle="3 surfaces">
        <div class="space-y-3">
            <div class="flex flex-wrap items-center justify-between gap-2">
                <SegmentedControl
                    v-model="surface"
                    :options="surfaceOptions"
                    label="Preview surface"
                    size="xs"
                />
                <SegmentedControl
                    v-if="surface === 'join'"
                    v-model="previewLocale"
                    :options="localeOptions"
                    label="Preview locale"
                    size="xs"
                />
            </div>

            <!-- Surface 1: Discord /join Collapsible (Plan C) -->
            <template v-if="surface === 'join'">
                <div
                    class="flex items-center justify-between gap-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                >
                    <span>
                        {{
                            props.notifyOnJoin
                                ? "Shown collapsed inside /join"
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

                <div
                    class="rounded-lg border border-neutral-200 border-l-3 border-l-neutral-900 bg-neutral-50/70 px-3.5 py-3 text-[13px]/5 dark:border-neutral-800 dark:border-l-neutral-200 dark:bg-neutral-900/50"
                >
                    <p class="font-semibold text-neutral-950 dark:text-white">
                        {{
                            previewLocale === "en"
                                ? "Joined voice channel"
                                : "ボイスチャンネルに参加しました"
                        }}
                    </p>
                    <p class="mt-0.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                        {{
                            previewLocale === "en"
                                ? "Reading #general · Volume 100% · Speed 1.0x"
                                : "#一般 を読み上げ中 · 音量 100% · 速度 1.0x"
                        }}
                    </p>

                    <div
                        class="mt-2.5 flex flex-wrap gap-1.5 text-[11px]/4 text-neutral-600 dark:text-neutral-300"
                    >
                        <span class="rounded bg-neutral-200/70 px-2 py-0.5 dark:bg-neutral-800">
                            {{ previewLocale === "en" ? "Voice" : "声の設定" }}
                        </span>
                        <span class="rounded bg-neutral-200/70 px-2 py-0.5 dark:bg-neutral-800">
                            {{ previewLocale === "en" ? "Skip" : "スキップ" }}
                        </span>
                        <span class="rounded bg-neutral-200/70 px-2 py-0.5 dark:bg-neutral-800">
                            {{ previewLocale === "en" ? "Leave" : "退出" }}
                        </span>
                    </div>

                    <div
                        class="mt-3 border-t border-neutral-200 pt-2.5 dark:border-neutral-800"
                        :class="{ 'opacity-50': !props.notifyOnJoin }"
                    >
                        <button
                            type="button"
                            class="flex w-full cursor-pointer items-start justify-between gap-2 text-left"
                            @click="joinExpanded = !joinExpanded"
                        >
                            <div class="min-w-0">
                                <p
                                    class="text-[12px]/4 font-semibold text-neutral-900 dark:text-neutral-100"
                                >
                                    {{ collapsibleLabel }}
                                </p>
                                <p
                                    class="mt-0.5 truncate text-[11px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ collapsibleDesc }}
                                </p>
                            </div>
                            <UIcon
                                name="i-ph-caret-down"
                                class="mt-0.5 size-3.5 shrink-0 text-neutral-500 transition-transform duration-150 dark:text-neutral-400"
                                :class="joinExpanded ? 'rotate-0' : '-rotate-90'"
                            />
                        </button>

                        <div
                            v-if="joinExpanded"
                            class="mt-2.5 space-y-2 border-t border-neutral-200/80 pt-2.5 dark:border-neutral-800/80"
                        >
                            <p class="text-[13px]/5 text-neutral-900 dark:text-neutral-100">
                                <span>{{ primaryCategory.emoji }} </span>
                                <strong class="font-semibold">{{ displayTitle }}</strong>
                                <span
                                    class="ml-1 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                                >
                                    ({{ categoriesLine }} ·
                                    <code class="font-id">{{ normalizedVersion }}</code> ·
                                    {{ todayLabel }})
                                </span>
                            </p>
                            <p
                                class="text-[13px]/5 leading-relaxed text-neutral-700 dark:text-neutral-300"
                            >
                                {{ displayLead }}
                            </p>
                            <div class="flex flex-wrap gap-1.5 pt-1 text-[11px]/4">
                                <span
                                    class="rounded bg-neutral-200/70 px-2 py-0.5 font-medium text-neutral-700 dark:bg-neutral-800 dark:text-neutral-300"
                                >
                                    {{
                                        previewLocale === "en" ? "Past updates" : "過去の更新を見る"
                                    }}
                                </span>
                                <span
                                    class="rounded bg-neutral-200/70 px-2 py-0.5 font-medium text-neutral-700 dark:bg-neutral-800 dark:text-neutral-300"
                                >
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

                <p
                    v-if="leadClampedInJoin"
                    class="text-[12px]/4 text-amber-700 dark:text-amber-400"
                >
                    Extracted {{ previewLocale.toUpperCase() }} lead is {{ activeLeadLen }} chars.
                    Discord /join truncates lead lines at 180 chars (full notes still show on
                    /changelog).
                </p>
            </template>

            <!-- Surface 2: Official #announcements (JA + Ephemeral Translate) -->
            <template v-else-if="surface === 'announce'">
                <div
                    class="rounded-lg border border-neutral-200 border-l-3 border-l-neutral-900 bg-neutral-50/70 px-3.5 py-3 text-[13px]/5 dark:border-neutral-800 dark:border-l-neutral-200 dark:bg-neutral-900/50"
                >
                    <p class="font-semibold text-neutral-950 dark:text-white">
                        {{ primaryCategory.emoji }}
                        <code class="font-id text-[12px]/4">{{ normalizedVersion }}</code>
                        {{ props.titleJa.trim() || "タイトル未入力" }}
                    </p>
                    <p class="mt-0.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                        {{ categoriesLineJa }} · {{ todayLabel }}
                    </p>
                    <p
                        class="mt-2 whitespace-pre-line text-[12.5px]/5 text-neutral-700 dark:text-neutral-300"
                    >
                        {{ announceExcerptJa }}
                    </p>
                    <p class="mt-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                        詳細:
                        <code class="font-id text-[11px]/4">
                            /changelog#{{ normalizedVersion }}
                        </code>
                    </p>
                    <div
                        class="mt-2.5 flex flex-wrap items-center gap-1.5 border-t border-neutral-200 pt-2.5 text-[11px]/4 dark:border-neutral-800"
                    >
                        <button
                            type="button"
                            class="cursor-pointer rounded bg-neutral-200/80 px-2 py-1 font-medium text-neutral-800 transition-colors duration-150 hover:bg-neutral-300/80 dark:bg-neutral-800 dark:text-neutral-200 dark:hover:bg-neutral-700"
                            @click="showTranslatePreview = !showTranslatePreview"
                        >
                            🌐 Translate
                        </button>
                        <span
                            class="rounded bg-neutral-200/70 px-2 py-1 font-medium text-neutral-700 dark:bg-neutral-800 dark:text-neutral-300"
                        >
                            Web で詳しく見る ↗
                        </span>
                    </div>
                </div>

                <div
                    v-if="showTranslatePreview"
                    class="rounded-lg border border-dashed border-neutral-300 px-3.5 py-2.5 text-[12.5px]/5 dark:border-neutral-700"
                >
                    <p class="text-[11px]/4 font-medium text-neutral-500 dark:text-neutral-400">
                        Ephemeral English reply (Only visible to clicker)
                    </p>
                    <p class="mt-1 font-semibold text-neutral-950 dark:text-white">
                        <code class="font-id text-[12px]/4">{{ normalizedVersion }}</code>
                        {{ props.titleEn.trim() || props.titleJa.trim() || "Untitled release" }}
                    </p>
                    <p class="mt-0.5 text-[11.5px]/4 text-neutral-500 dark:text-neutral-400">
                        {{ categoriesLineEn }}
                    </p>
                    <p class="mt-1.5 whitespace-pre-line text-neutral-700 dark:text-neutral-300">
                        {{ announceExcerptEn }}
                    </p>
                </div>

                <p class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    Click Translate above to preview the ephemeral English response. Inline
                    changelog link stays intact when crossposted to follower servers.
                </p>
            </template>

            <!-- Surface 3: GitHub Release -->
            <template v-else>
                <div
                    class="rounded-lg border border-neutral-200 bg-neutral-50/70 px-3.5 py-3 text-[13px]/5 dark:border-neutral-800 dark:bg-neutral-900/50"
                >
                    <div class="flex flex-wrap items-baseline justify-between gap-2">
                        <p class="font-semibold text-neutral-950 dark:text-white">
                            <code class="font-id text-[12px]/4">{{ normalizedVersion }}</code>
                            {{ props.titleEn.trim() || props.titleJa.trim() || "Untitled release" }}
                        </p>
                        <span class="font-id text-[11px]/4 text-neutral-500 dark:text-neutral-400">
                            tag: {{ normalizedVersion }}
                        </span>
                    </div>
                    <p
                        class="mt-2 whitespace-pre-line text-[12.5px]/5 text-neutral-700 dark:text-neutral-300"
                    >
                        {{ githubBodyPreview }}
                    </p>
                    <p
                        v-if="props.gitFromRef"
                        class="mt-2.5 border-t border-neutral-200 pt-2 font-id text-[11px]/4 text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                    >
                        Compare: {{ props.gitFromRef }}...{{ normalizedVersion }}
                    </p>
                </div>
                <p class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    English leads on GitHub Releases, followed by the Japanese notes and compare
                    link.
                </p>
            </template>
        </div>
    </AdminCard>
</template>
