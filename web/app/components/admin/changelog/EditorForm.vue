<script setup lang="ts">
import { Collapsible, CollapsiblePanel, CollapsibleTrigger } from "@ui-sdk/vue/collapsible";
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

interface StoredDraft {
    slug: string;
    version: string;
    category: ChangelogCategory;
    notifyOnJoin: boolean;
    titleJa: string;
    summaryJa: string;
    bodyJa: string;
    titleEn: string;
    summaryEn: string;
    bodyEn: string;
    savedAt: number;
}

const SLUG_RE = /^[a-z0-9]+(?:-[a-z0-9]+)*$/;
const DRAFT_STORAGE_KEY = "voicett:admin-changelog-new-draft:v1";

const props = withDefaults(
    defineProps<{
        entry?: AdminChangelogItem | null;
        submitting: boolean;
        deleting?: boolean;
        errorMessage: string | null;
        enableDraftPersistence?: boolean;
    }>(),
    {
        entry: null,
        deleting: false,
        enableDraftPersistence: false,
    },
);

const emit = defineEmits<{
    submit: [payload: ChangelogEditorSubmitPayload];
    delete: [entry: AdminChangelogItem];
    "update:dirty": [value: boolean];
}>();

const isEdit = computed(() => props.entry !== null);
const isBusy = computed(() => props.submitting || Boolean(props.deleting));
const confirmDelete = ref(false);
const localError = ref<string | null>(null);
const restoredDraftAt = ref<number | null>(null);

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

const baselineSignature = ref("");
let draftSaveTimer: ReturnType<typeof setTimeout> | null = null;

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

function serializeCurrentState(): string {
    return JSON.stringify({
        slug: slug.value,
        version: version.value,
        category: category.value,
        notifyOnJoin: notifyOnJoin.value,
        titleJa: titleJa.value,
        summaryJa: summaryJa.value,
        bodyJa: bodyJa.value,
        titleEn: titleEn.value,
        summaryEn: summaryEn.value,
        bodyEn: bodyEn.value,
    });
}

function clearSavedDraft(): void {
    if (draftSaveTimer !== null) {
        clearTimeout(draftSaveTimer);
        draftSaveTimer = null;
    }
    restoredDraftAt.value = null;
    if (import.meta.client) {
        try {
            window.localStorage.removeItem(DRAFT_STORAGE_KEY);
        } catch {
            // Ignore storage errors in restricted contexts.
        }
    }
}

function hydrateDefaults(): void {
    localError.value = null;
    confirmDelete.value = false;
    const entry = props.entry;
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
    baselineSignature.value = serializeCurrentState();
}

function restoreLocalDraftIfPresent(): void {
    if (!import.meta.client || !props.enableDraftPersistence || props.entry !== null) {
        return;
    }
    try {
        const raw = window.localStorage.getItem(DRAFT_STORAGE_KEY);
        if (!raw) {
            return;
        }
        const parsed = JSON.parse(raw) as Partial<StoredDraft>;
        if (!parsed || typeof parsed !== "object") {
            return;
        }
        const hasMeaningfulContent =
            (typeof parsed.titleJa === "string" && parsed.titleJa.trim().length > 0) ||
            (typeof parsed.summaryJa === "string" && parsed.summaryJa.trim().length > 0) ||
            (typeof parsed.bodyJa === "string" && parsed.bodyJa.trim().length > 0) ||
            (typeof parsed.titleEn === "string" && parsed.titleEn.trim().length > 0) ||
            (typeof parsed.summaryEn === "string" && parsed.summaryEn.trim().length > 0) ||
            (typeof parsed.bodyEn === "string" && parsed.bodyEn.trim().length > 0);
        if (!hasMeaningfulContent) {
            return;
        }
        if (typeof parsed.slug === "string" && parsed.slug.trim()) {
            slug.value = parsed.slug;
        }
        if (typeof parsed.version === "string") {
            version.value = parsed.version;
        }
        if (
            parsed.category === "feature" ||
            parsed.category === "improvement" ||
            parsed.category === "fix" ||
            parsed.category === "announcement"
        ) {
            category.value = parsed.category;
        }
        if (typeof parsed.notifyOnJoin === "boolean") {
            notifyOnJoin.value = parsed.notifyOnJoin;
        }
        if (typeof parsed.titleJa === "string") {
            titleJa.value = parsed.titleJa;
        }
        if (typeof parsed.summaryJa === "string") {
            summaryJa.value = parsed.summaryJa;
        }
        if (typeof parsed.bodyJa === "string") {
            bodyJa.value = parsed.bodyJa;
        }
        if (typeof parsed.titleEn === "string") {
            titleEn.value = parsed.titleEn;
        }
        if (typeof parsed.summaryEn === "string") {
            summaryEn.value = parsed.summaryEn;
        }
        if (typeof parsed.bodyEn === "string") {
            bodyEn.value = parsed.bodyEn;
        }
        showEnglish.value =
            titleEn.value.trim().length > 0 ||
            summaryEn.value.trim().length > 0 ||
            bodyEn.value.trim().length > 0;
        restoredDraftAt.value = typeof parsed.savedAt === "number" ? parsed.savedAt : Date.now();
    } catch {
        // Ignore corrupted draft JSON.
    }
}

function discardRestoredDraft(): void {
    clearSavedDraft();
    hydrateDefaults();
}

watch(
    () => props.entry,
    () => {
        hydrateDefaults();
    },
    { immediate: true },
);

const isDirty = computed(() => serializeCurrentState() !== baselineSignature.value);

watch(
    isDirty,
    (dirty) => {
        emit("update:dirty", dirty);
    },
    { immediate: true },
);

watch(
    [slug, version, category, notifyOnJoin, titleJa, summaryJa, bodyJa, titleEn, summaryEn, bodyEn],
    () => {
        if (!import.meta.client || !props.enableDraftPersistence || props.entry !== null) {
            return;
        }
        if (draftSaveTimer !== null) {
            clearTimeout(draftSaveTimer);
        }
        draftSaveTimer = setTimeout(() => {
            draftSaveTimer = null;
            if (!isDirty.value) {
                clearSavedDraft();
                return;
            }
            try {
                const draft: StoredDraft = {
                    slug: slug.value,
                    version: version.value,
                    category: category.value,
                    notifyOnJoin: notifyOnJoin.value,
                    titleJa: titleJa.value,
                    summaryJa: summaryJa.value,
                    bodyJa: bodyJa.value,
                    titleEn: titleEn.value,
                    summaryEn: summaryEn.value,
                    bodyEn: bodyEn.value,
                    savedAt: Date.now(),
                };
                window.localStorage.setItem(DRAFT_STORAGE_KEY, JSON.stringify(draft));
            } catch {
                // Ignore storage quota errors.
            }
        }, 350);
    },
);

onMounted(() => {
    restoreLocalDraftIfPresent();
});

onBeforeUnmount(() => {
    if (draftSaveTimer !== null) {
        clearTimeout(draftSaveTimer);
        draftSaveTimer = null;
    }
});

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

function markSaved(): void {
    baselineSignature.value = serializeCurrentState();
    clearSavedDraft();
}

const displayedError = computed(() => localError.value ?? props.errorMessage);
const canDelete = computed(() => props.entry !== null && props.entry.status !== "published");

defineExpose({
    submitStatus: handleSubmit,
    markSaved,
    clearSavedDraft,
    isDirty,
});
</script>

<template>
    <div class="space-y-6">
        <UAlert
            v-if="displayedError"
            color="error"
            variant="subtle"
            icon="i-ph-warning-circle"
            :description="displayedError"
        />

        <UAlert
            v-if="restoredDraftAt !== null"
            color="warning"
            variant="subtle"
            icon="i-ph-floppy-disk"
            title="Restored local draft."
            description="Your unfinished changelog draft was recovered from this browser."
            :ui="{
                root: 'flex-col items-stretch gap-3 md:flex-row md:items-center md:justify-between md:gap-4',
                actions: 'mt-0 ps-7 md:ps-0 shrink-0',
            }"
        >
            <template #actions>
                <UButton
                    color="neutral"
                    variant="outline"
                    size="xs"
                    label="Discard draft"
                    @click="discardRestoredDraft"
                />
            </template>
        </UAlert>

        <div class="grid grid-cols-1 gap-6 xl:grid-cols-[minmax(0,1fr)_23rem] xl:items-start">
            <div class="space-y-6">
                <AdminCard title="Metadata" subtitle="Routing &amp; Discord notice">
                    <div class="space-y-4">
                        <div class="grid grid-cols-1 gap-4 sm:grid-cols-[minmax(0,1fr)_10rem]">
                            <div>
                                <label
                                    for="cl-slug"
                                    class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                                >
                                    Slug
                                    <span
                                        class="font-normal text-neutral-500 dark:text-neutral-400"
                                    >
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
                                    <span
                                        class="font-normal text-neutral-500 dark:text-neutral-400"
                                    >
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
                    </div>
                </AdminCard>

                <AdminCard title="Japanese (Required)" meta="Primary copy for Discord &amp; Web">
                    <div class="space-y-4">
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
                                :rows="6"
                                placeholder="Web の /changelog にのみ表示される詳しい補足（箇条書きは行頭に「- 」）"
                                class="w-full"
                                size="sm"
                            />
                        </div>
                    </div>
                </AdminCard>

                <Collapsible
                    v-model:open="showEnglish"
                    class="rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950"
                >
                    <CollapsibleTrigger
                        class="group flex w-full cursor-pointer select-none items-center justify-between gap-3 px-4 py-4 text-left transition-colors hover:bg-neutral-50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 sm:px-5 dark:hover:bg-neutral-900/50 dark:focus-visible:outline-white"
                    >
                        <div class="flex min-w-0 items-baseline gap-2">
                            <span
                                class="text-trim text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                            >
                                English translation
                            </span>
                            <span class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                                Optional · falls back to Japanese
                            </span>
                        </div>
                        <UIcon
                            name="i-ph-caret-down"
                            class="size-4 shrink-0 -rotate-90 text-neutral-500 group-data-open:rotate-0 dark:text-neutral-400"
                        />
                    </CollapsibleTrigger>

                    <CollapsiblePanel
                        class="space-y-4 border-t border-neutral-200 p-4 sm:p-5 dark:border-neutral-800"
                    >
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
                                placeholder="Short English summary shown to English Discord &amp; Web users."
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
                                :rows="6"
                                placeholder="Optional longer details for /changelog."
                                class="w-full"
                                size="sm"
                            />
                        </div>
                    </CollapsiblePanel>
                </Collapsible>

                <div
                    class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-neutral-200 bg-white px-4 py-3.5 sm:px-5 dark:border-neutral-800 dark:bg-neutral-950"
                >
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
                        <span
                            v-else-if="props.enableDraftPersistence && isDirty"
                            class="text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                        >
                            Draft auto-saved locally
                        </span>
                    </div>

                    <div class="flex flex-wrap items-center gap-2">
                        <UButton
                            to="/admin/changelog"
                            color="neutral"
                            variant="ghost"
                            size="sm"
                            :disabled="isBusy"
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
                                handleSubmit(
                                    props.entry?.status === 'archived' ? 'archived' : 'draft',
                                )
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
            </div>

            <div class="xl:sticky xl:top-6">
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
        </div>
    </div>
</template>
