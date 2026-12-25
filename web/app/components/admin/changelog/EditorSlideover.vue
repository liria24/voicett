<script setup lang="ts">
import type {
    AdminChangelogItem,
    ChangelogCategory,
    ChangelogStatus,
} from "~~/shared/types/voicett";
import { countCodePoints } from "~~/shared/utils/changelog-text";

export interface ChangelogEditorSubmitPayload {
    id?: number;
    slug: string;
    version: string;
    category: ChangelogCategory;
    status: ChangelogStatus;
    notify_on_join: boolean;
    title_ja: string;
    summary_ja: string;
    body_ja: string;
    title_en: string;
    summary_en: string;
    body_en: string;
}

const props = defineProps<{
    open: boolean;
    entry: AdminChangelogItem | null;
    submitting: boolean;
    deleting?: boolean;
    errorMessage: string | null;
}>();

const emit = defineEmits<{
    "update:open": [value: boolean];
    submit: [payload: ChangelogEditorSubmitPayload];
    delete: [entry: AdminChangelogItem];
}>();

const isBusy = computed(() => props.submitting || Boolean(props.deleting));

const isOpen = computed({
    get: () => props.open,
    set: (value: boolean) => {
        if (!value && isBusy.value) {
            return;
        }
        emit("update:open", value);
    },
});

const isEdit = computed(() => props.entry !== null);
const confirmDelete = ref(false);

const slug = ref("");
const version = ref("");
const category = ref<ChangelogCategory>("feature");
const notifyOnJoin = ref(true);
const titleJa = ref("");
const summaryJa = ref("");
const bodyJa = ref("");
const titleEn = ref("");
const summaryEn = ref("");
const bodyEn = ref("");
const showEnglish = ref(false);
const localError = ref<string | null>(null);

const categoryOptions: { label: string; value: ChangelogCategory }[] = [
    { label: "Feature", value: "feature" },
    { label: "Improvement", value: "improvement" },
    { label: "Fix", value: "fix" },
    { label: "Announcement", value: "announcement" },
];

function defaultSlugPrefix(): string {
    const now = new Date();
    const y = now.getUTCFullYear();
    const m = String(now.getUTCMonth() + 1).padStart(2, "0");
    const d = String(now.getUTCDate()).padStart(2, "0");
    return `${y}-${m}-${d}-`;
}

function hydrateFromEntry(entry: AdminChangelogItem | null): void {
    localError.value = null;
    confirmDelete.value = false;
    if (entry) {
        slug.value = entry.slug;
        version.value = entry.version;
        category.value = entry.category;
        notifyOnJoin.value = entry.notify_on_join;
        titleJa.value = entry.title_ja;
        summaryJa.value = entry.summary_ja;
        bodyJa.value = entry.body_ja;
        titleEn.value = entry.title_en;
        summaryEn.value = entry.summary_en;
        bodyEn.value = entry.body_en;
        showEnglish.value =
            entry.title_en.trim().length > 0 ||
            entry.summary_en.trim().length > 0 ||
            entry.body_en.trim().length > 0;
    } else {
        slug.value = defaultSlugPrefix();
        version.value = "";
        category.value = "feature";
        notifyOnJoin.value = true;
        titleJa.value = "";
        summaryJa.value = "";
        bodyJa.value = "";
        titleEn.value = "";
        summaryEn.value = "";
        bodyEn.value = "";
        showEnglish.value = false;
    }
}

watch(
    () => [props.open, props.entry] as const,
    ([opened, entry]) => {
        if (opened) {
            hydrateFromEntry(entry);
        }
    },
    { immediate: true },
);

const SLUG_RE = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;

function handleSubmit(targetStatus: ChangelogStatus): void {
    localError.value = null;
    const normalizedSlug = slug.value.trim().toLowerCase();
    if (!normalizedSlug || !SLUG_RE.test(normalizedSlug)) {
        localError.value =
            "Slug must use lowercase letters, numbers, and hyphens (e.g. 2026-12-voice-update).";
        return;
    }
    if (!titleJa.value.trim()) {
        localError.value = "Japanese title is required.";
        return;
    }
    if (!summaryJa.value.trim()) {
        localError.value = "Japanese summary is required.";
        return;
    }

    emit("submit", {
        ...(props.entry ? { id: props.entry.id } : {}),
        slug: normalizedSlug,
        version: version.value.trim(),
        category: category.value,
        status: targetStatus,
        notify_on_join: notifyOnJoin.value,
        title_ja: titleJa.value.trim(),
        summary_ja: summaryJa.value.trim(),
        body_ja: bodyJa.value.trim(),
        title_en: titleEn.value.trim(),
        summary_en: summaryEn.value.trim(),
        body_en: bodyEn.value.trim(),
    });
}

const displayedError = computed(() => localError.value ?? props.errorMessage);
const canDelete = computed(() => props.entry !== null && props.entry.status !== "published");
</script>

<template>
    <USlideover
        v-model:open="isOpen"
        side="right"
        :dismissible="!isBusy"
        :close="{ disabled: isBusy }"
        :title="isEdit ? 'Edit changelog entry' : 'New changelog entry'"
        description="Japanese fields are required; English fields are optional and fall back to Japanese."
        :ui="{
            content: 'max-w-2xl',
        }"
    >
        <template #body>
            <div class="space-y-5">
                <UAlert
                    v-if="displayedError"
                    color="error"
                    variant="subtle"
                    icon="i-ph-warning-circle"
                    :description="displayedError"
                />

                <div class="grid grid-cols-1 gap-4 sm:grid-cols-[minmax(0,1fr)_10rem]">
                    <div>
                        <label
                            for="cl-slug"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Slug
                            <span class="font-normal text-neutral-500 dark:text-neutral-400">
                                (kebab-case)
                            </span>
                        </label>
                        <UInput
                            id="cl-slug"
                            v-model="slug"
                            placeholder="2026-12-voice-streaming"
                            class="font-id w-full"
                            size="sm"
                        />
                    </div>

                    <div>
                        <label
                            for="cl-version"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Version
                            <span class="font-normal text-neutral-500 dark:text-neutral-400">
                                (optional)
                            </span>
                        </label>
                        <UInput
                            id="cl-version"
                            v-model="version"
                            placeholder="v1.0.0"
                            class="font-id w-full"
                            size="sm"
                        />
                    </div>
                </div>

                <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 sm:items-end">
                    <div>
                        <label
                            for="cl-category"
                            class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                        >
                            Category
                        </label>
                        <USelect
                            id="cl-category"
                            v-model="category"
                            :items="categoryOptions"
                            value-key="value"
                            label-key="label"
                            color="neutral"
                            variant="outline"
                            size="sm"
                            class="w-full"
                        />
                    </div>

                    <div class="flex min-h-8 items-center">
                        <UCheckbox
                            v-model="notifyOnJoin"
                            label="Notify inside Discord /join panel"
                        />
                    </div>
                </div>

                <div class="space-y-4 border-t border-neutral-200 pt-5 dark:border-neutral-800">
                    <div class="flex items-baseline justify-between gap-2">
                        <h3 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                            Japanese (Required)
                        </h3>
                        <span class="text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                            Primary copy for Discord &amp; /changelog
                        </span>
                    </div>

                    <div>
                        <div class="mb-1.5 flex items-baseline justify-between gap-2">
                            <label
                                for="cl-title-ja"
                                class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Title (JA)
                            </label>
                            <span
                                class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                {{ countCodePoints(titleJa) }} / 100
                            </span>
                        </div>
                        <UInput
                            id="cl-title-ja"
                            v-model="titleJa"
                            placeholder="読み上げの応答速度を改善しました"
                            class="w-full"
                            size="sm"
                        />
                    </div>

                    <div>
                        <div class="mb-1.5 flex items-baseline justify-between gap-2">
                            <label
                                for="cl-summary-ja"
                                class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Summary (JA)
                            </label>
                            <span
                                class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                {{ countCodePoints(summaryJa) }} / 500
                            </span>
                        </div>
                        <UTextarea
                            id="cl-summary-ja"
                            v-model="summaryJa"
                            :rows="3"
                            placeholder="Discord の /join お知らせと /changelog に表示される簡潔な要約（1〜3行推奨）"
                            class="w-full"
                            size="sm"
                        />
                    </div>

                    <div>
                        <div class="mb-1.5 flex items-baseline justify-between gap-2">
                            <label
                                for="cl-body-ja"
                                class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Details (JA, optional)
                            </label>
                            <span
                                class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                {{ countCodePoints(bodyJa) }} / 4000
                            </span>
                        </div>
                        <UTextarea
                            id="cl-body-ja"
                            v-model="bodyJa"
                            :rows="4"
                            placeholder="Web の /changelog にのみ表示される詳しい補足（箇条書きは行頭に「- 」）"
                            class="w-full"
                            size="sm"
                        />
                    </div>
                </div>

                <div class="border-t border-neutral-200 pt-5 dark:border-neutral-800">
                    <button
                        type="button"
                        class="flex w-full cursor-pointer select-none items-center justify-between rounded text-left text-[13px]/5 font-medium text-neutral-700 transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-300 dark:hover:text-white dark:focus-visible:outline-white"
                        :aria-expanded="showEnglish"
                        @click="showEnglish = !showEnglish"
                    >
                        <span>English translation (Optional)</span>
                        <UIcon
                            :name="showEnglish ? 'i-ph-caret-up' : 'i-ph-caret-down'"
                            class="size-4 text-neutral-500 dark:text-neutral-400"
                        />
                    </button>

                    <div v-if="showEnglish" class="mt-4 space-y-4">
                        <p class="text-[12px]/4 text-pretty text-neutral-500 dark:text-neutral-400">
                            Leave blank to fall back cleanly to Japanese on English views.
                        </p>
                        <div>
                            <label
                                for="cl-title-en"
                                class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Title (EN)
                            </label>
                            <UInput
                                id="cl-title-en"
                                v-model="titleEn"
                                placeholder="Faster speech playback response"
                                class="w-full"
                                size="sm"
                            />
                        </div>
                        <div>
                            <label
                                for="cl-summary-en"
                                class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Summary (EN)
                            </label>
                            <UTextarea
                                id="cl-summary-en"
                                v-model="summaryEn"
                                :rows="3"
                                placeholder="Short English summary shown to English Discord & Web users."
                                class="w-full"
                                size="sm"
                            />
                        </div>
                        <div>
                            <label
                                for="cl-body-en"
                                class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Details (EN, optional)
                            </label>
                            <UTextarea
                                id="cl-body-en"
                                v-model="bodyEn"
                                :rows="4"
                                placeholder="Optional longer details for /changelog."
                                class="w-full"
                                size="sm"
                            />
                        </div>
                    </div>
                </div>

                <AdminChangelogDiscordPreview
                    :category="category"
                    :version="version"
                    :notify-on-join="notifyOnJoin"
                    :title-ja="titleJa"
                    :summary-ja="summaryJa"
                    :title-en="titleEn"
                    :summary-en="summaryEn"
                />
            </div>
        </template>

        <template #footer>
            <div class="flex w-full flex-wrap items-center justify-between gap-2">
                <div class="flex items-center gap-2">
                    <template v-if="canDelete && props.entry">
                        <template v-if="confirmDelete">
                            <UButton
                                color="error"
                                variant="solid"
                                size="sm"
                                :loading="Boolean(props.deleting)"
                                :disabled="props.submitting"
                                @click="emit('delete', props.entry)"
                            >
                                Confirm delete
                            </UButton>
                            <UButton
                                color="neutral"
                                variant="ghost"
                                size="sm"
                                :disabled="isBusy"
                                @click="confirmDelete = false"
                            >
                                Keep
                            </UButton>
                        </template>
                        <UButton
                            v-else
                            color="error"
                            variant="ghost"
                            size="sm"
                            icon="i-ph-trash"
                            :disabled="isBusy"
                            @click="confirmDelete = true"
                        >
                            Delete
                        </UButton>
                    </template>
                </div>

                <div class="flex flex-wrap items-center gap-2">
                    <UButton
                        color="neutral"
                        variant="ghost"
                        size="sm"
                        :disabled="isBusy"
                        @click="isOpen = false"
                    >
                        Cancel
                    </UButton>

                    <UButton
                        v-if="!isEdit || props.entry?.status !== 'published'"
                        color="neutral"
                        variant="outline"
                        size="sm"
                        :loading="props.submitting"
                        :disabled="Boolean(props.deleting)"
                        @click="
                            handleSubmit(props.entry?.status === 'archived' ? 'archived' : 'draft')
                        "
                    >
                        {{ isEdit ? "Save changes" : "Save draft" }}
                    </UButton>

                    <UButton
                        color="primary"
                        variant="solid"
                        size="sm"
                        :loading="props.submitting"
                        :disabled="Boolean(props.deleting)"
                        @click="handleSubmit('published')"
                    >
                        {{
                            props.entry?.status === "published"
                                ? "Save published"
                                : "Save & publish"
                        }}
                    </UButton>
                </div>
            </div>
        </template>
    </USlideover>
</template>
