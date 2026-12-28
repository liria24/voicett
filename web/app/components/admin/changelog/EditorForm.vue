<script setup lang="ts">
import { Collapsible, CollapsiblePanel, CollapsibleTrigger } from "@ui-sdk/vue/collapsible";
import type {
    AdminChangelogItem,
    ChangelogCategory,
    ChangelogStatus,
} from "~~/shared/types/voicett";
import {
    CHANGELOG_CATEGORIES,
    MAX_CHANGELOG_BODY_RUNES,
    MAX_CHANGELOG_TITLE_RUNES,
    extractChangelogLeadParagraph,
    normalizeChangelogCategories,
    normalizeChangelogVersion,
    suggestNextPrideVersions,
} from "~~/shared/utils/changelog-text";
import { countCodePoints } from "~~/shared/utils/text";

export interface ChangelogEditorSubmitPayload {
    id?: number;
    version: string;
    categories: ChangelogCategory[];
    status: ChangelogStatus;
    notify_on_join: boolean;
    title_ja: string;
    body_ja: string;
    title_en: string;
    body_en: string;
    git_from_ref?: string;
    git_to_sha?: string;
}

interface StoredDraft {
    version: string;
    categories: ChangelogCategory[];
    notifyOnJoin: boolean;
    titleJa: string;
    bodyJa: string;
    titleEn: string;
    bodyEn: string;
    gitFromRef: string;
    gitToSha: string;
    savedAt: number;
}

const DRAFT_STORAGE_KEY = "voicett:admin-changelog-new-draft:v2";

const props = withDefaults(
    defineProps<{
        entry?: AdminChangelogItem | null;
        latestVersion?: string | null;
        submitting: boolean;
        deleting?: boolean;
        errorMessage: string | null;
        enableDraftPersistence?: boolean;
    }>(),
    {
        entry: null,
        latestVersion: null,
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

const version = ref("");
const categories = ref<ChangelogCategory[]>(["feature"]);
const notifyOnJoin = ref(true);
const titleJa = ref("");
const bodyJa = ref("");
const titleEn = ref("");
const bodyEn = ref("");
const gitFromRef = ref("");
const gitToSha = ref("");
const showEnglish = ref(false);
const showGitMeta = ref(false);

const baselineSignature = ref("");
let draftSaveTimer: ReturnType<typeof setTimeout> | null = null;

const categoryOptions: ReadonlyArray<{ label: string; value: ChangelogCategory; hint: string }> = [
    { label: "Feature", value: "feature", hint: "New capability" },
    { label: "Improvement", value: "improvement", hint: "Speed, UX, polish" },
    { label: "Fix", value: "fix", hint: "Bug or stability fix" },
    { label: "Announcement", value: "announcement", hint: "Notice or policy" },
];

const suggestedVersions = computed(() => suggestNextPrideVersions(props.latestVersion));

function toggleCategory(cat: ChangelogCategory, checked: boolean | "indeterminate"): void {
    const isChecked = checked === true;
    const current = new Set<ChangelogCategory>(categories.value);
    if (isChecked) {
        current.add(cat);
    } else {
        current.delete(cat);
    }
    categories.value = CHANGELOG_CATEGORIES.filter((c) => current.has(c));
}

function serializeCurrentState(): string {
    return JSON.stringify({
        version: version.value,
        categories: categories.value,
        notifyOnJoin: notifyOnJoin.value,
        titleJa: titleJa.value,
        bodyJa: bodyJa.value,
        titleEn: titleEn.value,
        bodyEn: bodyEn.value,
        gitFromRef: gitFromRef.value,
        gitToSha: gitToSha.value,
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
        version.value = entry.version;
        categories.value = normalizeChangelogCategories(entry.categories) ?? ["feature"];
        notifyOnJoin.value = entry.notify_on_join;
        titleJa.value = entry.title_ja;
        bodyJa.value = entry.body_ja;
        titleEn.value = entry.title_en;
        bodyEn.value = entry.body_en;
        gitFromRef.value = entry.git_from_ref ?? "";
        gitToSha.value = entry.git_to_sha ?? "";
        showEnglish.value = entry.title_en.trim().length > 0 || entry.body_en.trim().length > 0;
        showGitMeta.value =
            Boolean(entry.git_from_ref?.trim()) || Boolean(entry.git_to_sha?.trim());
    } else {
        version.value = suggestedVersions.value.patch;
        categories.value = ["feature"];
        notifyOnJoin.value = true;
        titleJa.value = "";
        bodyJa.value = "";
        titleEn.value = "";
        bodyEn.value = "";
        gitFromRef.value = "";
        gitToSha.value = "";
        showEnglish.value = false;
        showGitMeta.value = false;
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
            (typeof parsed.bodyJa === "string" && parsed.bodyJa.trim().length > 0) ||
            (typeof parsed.titleEn === "string" && parsed.titleEn.trim().length > 0) ||
            (typeof parsed.bodyEn === "string" && parsed.bodyEn.trim().length > 0);
        if (!hasMeaningfulContent) {
            return;
        }
        if (typeof parsed.version === "string" && parsed.version.trim()) {
            version.value = parsed.version;
        }
        const restoredCats = normalizeChangelogCategories(parsed.categories);
        if (restoredCats) {
            categories.value = restoredCats;
        }
        if (typeof parsed.notifyOnJoin === "boolean") {
            notifyOnJoin.value = parsed.notifyOnJoin;
        }
        if (typeof parsed.titleJa === "string") {
            titleJa.value = parsed.titleJa;
        }
        if (typeof parsed.bodyJa === "string") {
            bodyJa.value = parsed.bodyJa;
        }
        if (typeof parsed.titleEn === "string") {
            titleEn.value = parsed.titleEn;
        }
        if (typeof parsed.bodyEn === "string") {
            bodyEn.value = parsed.bodyEn;
        }
        if (typeof parsed.gitFromRef === "string") {
            gitFromRef.value = parsed.gitFromRef;
        }
        if (typeof parsed.gitToSha === "string") {
            gitToSha.value = parsed.gitToSha;
        }
        showEnglish.value = titleEn.value.trim().length > 0 || bodyEn.value.trim().length > 0;
        showGitMeta.value = gitFromRef.value.trim().length > 0 || gitToSha.value.trim().length > 0;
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
    [version, categories, notifyOnJoin, titleJa, bodyJa, titleEn, bodyEn, gitFromRef, gitToSha],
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
                    version: version.value,
                    categories: [...categories.value],
                    notifyOnJoin: notifyOnJoin.value,
                    titleJa: titleJa.value,
                    bodyJa: bodyJa.value,
                    titleEn: titleEn.value,
                    bodyEn: bodyEn.value,
                    gitFromRef: gitFromRef.value,
                    gitToSha: gitToSha.value,
                    savedAt: Date.now(),
                };
                window.localStorage.setItem(DRAFT_STORAGE_KEY, JSON.stringify(draft));
            } catch {
                // Ignore storage quota errors.
            }
        }, 350);
    },
    { deep: true },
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

const extractedLeadJa = computed(() => extractChangelogLeadParagraph(bodyJa.value));
const extractedLeadEn = computed(() => extractChangelogLeadParagraph(bodyEn.value));

function handleSubmit(targetStatus: ChangelogStatus): void {
    localError.value = null;
    const normalizedVersion = normalizeChangelogVersion(version.value);
    if (!normalizedVersion) {
        localError.value =
            "Version must follow Pride Versioning (e.g. v1.0.0). Slug, tag, and anchor share this version.";
        return;
    }
    const normalizedCategories = normalizeChangelogCategories(categories.value);
    if (!normalizedCategories) {
        localError.value = "Select at least one category.";
        return;
    }
    if (!titleJa.value.trim()) {
        localError.value = "Japanese title is required.";
        return;
    }
    if (!bodyJa.value.trim()) {
        localError.value = "Japanese release notes are required.";
        return;
    }

    emit("submit", {
        ...(props.entry ? { id: props.entry.id } : {}),
        version: normalizedVersion,
        categories: normalizedCategories,
        status: targetStatus,
        notify_on_join: notifyOnJoin.value,
        title_ja: titleJa.value.trim(),
        body_ja: bodyJa.value.trim(),
        title_en: titleEn.value.trim(),
        body_en: bodyEn.value.trim(),
        ...(isEdit.value || gitFromRef.value.trim()
            ? { git_from_ref: gitFromRef.value.trim() }
            : {}),
        ...(isEdit.value || gitToSha.value.trim() ? { git_to_sha: gitToSha.value.trim() } : {}),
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

        <div class="grid grid-cols-1 gap-6 xl:grid-cols-[minmax(0,1fr)_24rem] xl:items-start">
            <div class="space-y-6">
                <AdminCard title="Release identity" micro-subtitle="Version = slug = tag">
                    <div class="space-y-5">
                        <div>
                            <div class="mb-1.5 flex flex-wrap items-baseline justify-between gap-2">
                                <label
                                    for="cl-version"
                                    class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                                >
                                    Version
                                    <span
                                        class="font-normal text-neutral-500 dark:text-neutral-400"
                                    >
                                        (Pride Versioning, e.g. v1.0.0)
                                    </span>
                                </label>
                                <div
                                    v-if="!isEdit && !suggestedVersions.initial"
                                    class="flex items-center gap-2 text-[12px]/4"
                                >
                                    <span class="text-neutral-500 dark:text-neutral-400">
                                        Next:
                                    </span>
                                    <button
                                        type="button"
                                        class="font-id cursor-pointer text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                                        @click="version = suggestedVersions.patch"
                                    >
                                        {{ suggestedVersions.patch }}
                                    </button>
                                    <button
                                        type="button"
                                        class="font-id cursor-pointer text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                                        @click="version = suggestedVersions.minor"
                                    >
                                        {{ suggestedVersions.minor }}
                                    </button>
                                    <button
                                        type="button"
                                        class="font-id cursor-pointer text-neutral-700 underline-offset-2 hover:underline dark:text-neutral-300"
                                        @click="version = suggestedVersions.major"
                                    >
                                        {{ suggestedVersions.major }}
                                    </button>
                                </div>
                            </div>
                            <UInput
                                id="cl-version"
                                v-model="version"
                                placeholder="v1.0.0"
                                class="font-id w-full sm:max-w-xs"
                                size="sm"
                            />
                            <p class="mt-1.5 text-[12px]/4 text-neutral-500 dark:text-neutral-400">
                                Used directly as the GitHub Release tag, Atom entry ID, and
                                <code class="font-id"
                                    >/changelog#{{ version.trim() || "v1.0.0" }}</code
                                >
                                anchor.
                            </p>
                        </div>

                        <div>
                            <p
                                class="mb-2 text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Categories
                                <span class="font-normal text-neutral-500 dark:text-neutral-400">
                                    (select one or more)
                                </span>
                            </p>
                            <div class="grid grid-cols-2 gap-3 sm:grid-cols-4">
                                <UCheckbox
                                    v-for="opt in categoryOptions"
                                    :key="opt.value"
                                    :model-value="categories.includes(opt.value)"
                                    :label="opt.label"
                                    :description="opt.hint"
                                    @update:model-value="toggleCategory(opt.value, $event)"
                                />
                            </div>
                        </div>

                        <div class="border-t border-neutral-100 pt-4 dark:border-neutral-900">
                            <UCheckbox
                                v-model="notifyOnJoin"
                                label="Show inside Discord /join collapsible notice"
                                description="Uncheck for minor Web-only or internal announcements."
                            />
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
                                    {{ countCodePoints(titleJa) }} / {{ MAX_CHANGELOG_TITLE_RUNES }}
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
                                    for="cl-body-ja"
                                    class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                                >
                                    Release notes (JA, Markdown)
                                </label>
                                <span
                                    class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ countCodePoints(bodyJa) }} / {{ MAX_CHANGELOG_BODY_RUNES }}
                                </span>
                            </div>
                            <UTextarea
                                id="cl-body-ja"
                                v-model="bodyJa"
                                :rows="10"
                                placeholder="最初の段落が /join と Atom の要約になります。見出し（##）や箇条書き（- ）を使って整理してください。"
                                class="w-full"
                                size="sm"
                            />
                            <p
                                v-if="extractedLeadJa"
                                class="mt-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                <span class="font-medium text-neutral-700 dark:text-neutral-300">
                                    Extracted lead:
                                </span>
                                {{ extractedLeadJa }}
                            </p>
                        </div>
                    </div>
                </AdminCard>

                <Collapsible
                    v-model:open="showEnglish"
                    class="rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950"
                >
                    <CollapsibleTrigger
                        class="group flex w-full cursor-pointer select-none items-center justify-between gap-3 px-4 py-4 text-left transition-colors duration-150 hover:bg-neutral-50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 sm:px-5 dark:hover:bg-neutral-900/50 dark:focus-visible:outline-white"
                    >
                        <div class="flex min-w-0 items-baseline gap-2">
                            <span
                                class="text-trim text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                            >
                                English translation
                            </span>
                            <span class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                                Used for English /join, #announcements Translate, and GitHub Release
                            </span>
                        </div>
                        <UIcon
                            name="i-ph-caret-down"
                            class="size-4 shrink-0 -rotate-90 text-neutral-500 transition-transform duration-150 group-data-open:rotate-0 dark:text-neutral-400"
                        />
                    </CollapsibleTrigger>

                    <CollapsiblePanel
                        class="space-y-4 border-t border-neutral-200 p-4 sm:p-5 dark:border-neutral-800"
                    >
                        <div>
                            <div class="mb-1.5 flex items-baseline justify-between gap-2">
                                <label
                                    for="cl-title-en"
                                    class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                                >
                                    Title (EN)
                                </label>
                                <span
                                    class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ countCodePoints(titleEn) }} / {{ MAX_CHANGELOG_TITLE_RUNES }}
                                </span>
                            </div>
                            <UInput
                                id="cl-title-en"
                                v-model="titleEn"
                                placeholder="Faster voice playback and cleaner /join updates"
                                class="w-full"
                                size="sm"
                            />
                        </div>
                        <div>
                            <div class="mb-1.5 flex items-baseline justify-between gap-2">
                                <label
                                    for="cl-body-en"
                                    class="block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                                >
                                    Release notes (EN, Markdown)
                                </label>
                                <span
                                    class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ countCodePoints(bodyEn) }} / {{ MAX_CHANGELOG_BODY_RUNES }}
                                </span>
                            </div>
                            <UTextarea
                                id="cl-body-en"
                                v-model="bodyEn"
                                :rows="8"
                                placeholder="Opening lead paragraph followed by Markdown sections and bullet points."
                                class="w-full"
                                size="sm"
                            />
                            <p
                                v-if="extractedLeadEn"
                                class="mt-2 text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                <span class="font-medium text-neutral-700 dark:text-neutral-300">
                                    Extracted lead:
                                </span>
                                {{ extractedLeadEn }}
                            </p>
                        </div>
                    </CollapsiblePanel>
                </Collapsible>

                <Collapsible
                    v-model:open="showGitMeta"
                    class="rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950"
                >
                    <CollapsibleTrigger
                        class="group flex w-full cursor-pointer select-none items-center justify-between gap-3 px-4 py-4 text-left transition-colors duration-150 hover:bg-neutral-50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 sm:px-5 dark:hover:bg-neutral-900/50 dark:focus-visible:outline-white"
                    >
                        <div class="flex min-w-0 items-baseline gap-2">
                            <span
                                class="text-trim text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                            >
                                Git release range
                            </span>
                            <span class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                                Optional · used for GitHub Release compare links and tag target
                            </span>
                        </div>
                        <UIcon
                            name="i-ph-caret-down"
                            class="size-4 shrink-0 -rotate-90 text-neutral-500 transition-transform duration-150 group-data-open:rotate-0 dark:text-neutral-400"
                        />
                    </CollapsibleTrigger>

                    <CollapsiblePanel
                        class="grid grid-cols-1 gap-4 border-t border-neutral-200 p-4 sm:grid-cols-2 sm:p-5 dark:border-neutral-800"
                    >
                        <div>
                            <label
                                for="cl-git-from-ref"
                                class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Previous ref
                            </label>
                            <UInput
                                id="cl-git-from-ref"
                                v-model="gitFromRef"
                                placeholder="v1.0.0"
                                class="font-id w-full"
                                size="sm"
                            />
                        </div>
                        <div>
                            <label
                                for="cl-git-to-sha"
                                class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                            >
                                Target commit SHA
                            </label>
                            <UInput
                                id="cl-git-to-sha"
                                v-model="gitToSha"
                                placeholder="abc1234 (7-40 hex commit SHA, optional)"
                                class="font-id w-full"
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
                            v-else-if="props.entry?.status === 'published'"
                            class="text-[12px]/4 text-neutral-500 dark:text-neutral-400"
                        >
                            Saving updates Web, Atom, and /join immediately. Use Resync external to
                            update Discord &amp; GitHub.
                        </span>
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
                    :categories="categories"
                    :version="version"
                    :notify-on-join="notifyOnJoin"
                    :title-ja="titleJa"
                    :body-ja="bodyJa"
                    :title-en="titleEn"
                    :body-en="bodyEn"
                    :git-from-ref="gitFromRef"
                    :git-to-sha="gitToSha"
                />
            </div>
        </div>
    </div>
</template>
