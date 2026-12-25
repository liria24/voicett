<script setup lang="ts">
import type { ChangelogCategory } from "~~/shared/types/voicett";
import { countCodePoints, truncateCodePoints } from "~~/shared/utils/changelog-text";

const props = defineProps<{
    category: ChangelogCategory;
    version: string;
    notifyOnJoin: boolean;
    titleJa: string;
    summaryJa: string;
    titleEn: string;
    summaryEn: string;
}>();

const previewLocale = ref<"ja" | "en">("ja");

const hasFullEn = computed(
    () => props.titleEn.trim().length > 0 && props.summaryEn.trim().length > 0,
);
const hasAnyEn = computed(
    () => props.titleEn.trim().length > 0 || props.summaryEn.trim().length > 0,
);

const categoryDisplay = computed(() => {
    const isEn = previewLocale.value === "en";
    switch (props.category) {
        case "improvement":
            return { emoji: "⚡", label: isEn ? "Improvement" : "改善" };
        case "fix":
            return { emoji: "🛠️", label: isEn ? "Fix" : "修正" };
        case "announcement":
            return { emoji: "📢", label: isEn ? "Announcement" : "お知らせ" };
        default:
            return { emoji: "✨", label: isEn ? "New Feature" : "新機能" };
    }
});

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

const activeRawSummary = computed(() =>
    previewLocale.value === "en"
        ? props.summaryEn.trim() || props.summaryJa.trim()
        : props.summaryJa.trim(),
);

const displaySummary = computed(() => {
    const raw = activeRawSummary.value;
    if (!raw) {
        return previewLocale.value === "en"
            ? "Summary text appears here inside the Discord /join panel."
            : "ここに /join パネル内のお知らせ要約が表示されます。";
    }
    return truncateCodePoints(raw, 180);
});

const activeSummaryLen = computed(() => countCodePoints(activeRawSummary.value));
const summaryClampedInJoin = computed(() => activeSummaryLen.value > 180);

const todayLabel = computed(() => {
    const now = new Date();
    const y = now.getUTCFullYear();
    const m = String(now.getUTCMonth() + 1).padStart(2, "0");
    const d = String(now.getUTCDate()).padStart(2, "0");
    return previewLocale.value === "en" ? `${y}-${m}-${d}` : `${y}/${m}/${d}`;
});
</script>

<template>
    <div
        class="rounded-xl border border-neutral-200 bg-neutral-50 p-3.5 dark:border-neutral-800 dark:bg-neutral-900/60"
    >
        <div class="mb-2.5 flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2">
                <span class="text-[12px]/4 font-medium text-neutral-700 dark:text-neutral-300">
                    Discord /join preview
                </span>
                <span
                    class="rounded border px-1.5 py-0.5 text-[11px]/4"
                    :class="
                        props.notifyOnJoin
                            ? 'border-neutral-300 bg-white text-neutral-700 dark:border-neutral-700 dark:bg-neutral-950 dark:text-neutral-200'
                            : 'border-neutral-200 text-neutral-500 dark:border-neutral-800 dark:text-neutral-400'
                    "
                >
                    {{ props.notifyOnJoin ? "Shown on /join" : "Web & menu only" }}
                </span>
            </div>

            <div
                class="inline-flex items-center rounded-md border border-neutral-200 bg-white p-0.5 text-[11px]/4 dark:border-neutral-800 dark:bg-neutral-950"
            >
                <button
                    type="button"
                    class="text-trim cursor-pointer select-none rounded px-2 py-0.5 font-medium tracking-[0.02em] transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                    :class="
                        previewLocale === 'ja'
                            ? 'bg-neutral-900 text-white dark:bg-white dark:text-neutral-950'
                            : 'text-neutral-500 hover:text-neutral-900 dark:text-neutral-400 dark:hover:text-white'
                    "
                    @click="previewLocale = 'ja'"
                >
                    JA
                </button>
                <button
                    type="button"
                    class="text-trim cursor-pointer select-none rounded px-2 py-0.5 font-medium tracking-[0.02em] transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                    :class="
                        previewLocale === 'en'
                            ? 'bg-neutral-900 text-white dark:bg-white dark:text-neutral-950'
                            : 'text-neutral-500 hover:text-neutral-900 dark:text-neutral-400 dark:hover:text-white'
                    "
                    @click="previewLocale = 'en'"
                >
                    EN{{ hasFullEn ? "" : hasAnyEn ? " (partial)" : " (fallback)" }}
                </button>
            </div>
        </div>

        <div
            class="rounded-lg border-l-3 border-sky-500 bg-white px-3.5 py-3 text-[13px]/5 shadow-xs dark:bg-neutral-950"
        >
            <p class="font-semibold text-neutral-950 dark:text-white">
                {{ previewLocale === "en" ? "✨ What's New" : "✨ アップデートのお知らせ" }}
            </p>
            <p class="mt-1.5 text-[13px]/5 text-neutral-900 dark:text-neutral-100">
                <span>{{ categoryDisplay.emoji }} </span>
                <strong class="font-semibold">{{ displayTitle }}</strong>
                <span class="ml-1 text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                    ({{ categoryDisplay.label }}
                    <template v-if="props.version.trim()">
                        · <code class="font-id">{{ props.version.trim() }}</code>
                    </template>
                    · {{ todayLabel }})
                </span>
            </p>
            <p
                class="mt-1 whitespace-pre-line text-[13px]/5 leading-relaxed text-neutral-700 dark:text-neutral-300"
            >
                {{ displaySummary }}
            </p>
            <div
                class="mt-2.5 flex flex-wrap gap-2 border-t border-neutral-100 pt-2.5 text-[12px]/4 dark:border-neutral-800"
            >
                <span
                    class="rounded bg-neutral-100 px-2 py-1 font-medium text-neutral-700 dark:bg-neutral-900 dark:text-neutral-300"
                >
                    📋 {{ previewLocale === "en" ? "Past updates" : "過去の更新を見る" }}
                </span>
                <span
                    class="rounded bg-neutral-100 px-2 py-1 font-medium text-neutral-700 dark:bg-neutral-900 dark:text-neutral-300"
                >
                    {{ previewLocale === "en" ? "View on Web ↗" : "Web で詳しく見る ↗" }}
                </span>
            </div>
        </div>

        <p
            v-if="summaryClampedInJoin"
            class="mt-2 text-[12px]/4 text-amber-700 dark:text-amber-400"
        >
            {{ previewLocale.toUpperCase() }} summary is {{ activeSummaryLen }} chars — Discord
            /join truncates inline summaries at 180 chars (full text still shows on /changelog).
        </p>
    </div>
</template>
