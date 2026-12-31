<script setup lang="ts">
import type { AdminFeedbackItem } from "~~/shared/types/voicett";
import { stripMarkdownForIssueTitle } from "~~/shared/utils/feedback-markdown";
import { formatFeedbackCategory } from "~~/shared/utils/format";

export interface FeedbackIssueSubmitPayload {
    title: string;
    body: string;
    labels: string[];
    resolveFeedback: boolean;
}

const open = defineModel<boolean>("open", { required: true });

const props = defineProps<{
    target: AdminFeedbackItem | null;
    issueRepo: string;
    submitting: boolean;
    error: string | null;
}>();

const emit = defineEmits<{
    submit: [payload: FeedbackIssueSubmitPayload];
    "update:error": [value: string | null];
}>();

const title = ref("");
const body = ref("");
const labelsText = ref("");
const resolveAfter = ref(false);

function buildIssueDefaults(item: AdminFeedbackItem): {
    title: string;
    body: string;
    labels: string;
} {
    const firstLine = stripMarkdownForIssueTitle(item.message);
    const chars = Array.from(firstLine);
    const trimmedSummary = chars.length > 72 ? `${chars.slice(0, 69).join("")}...` : firstLine;
    const prefix =
        item.category === "bug"
            ? "[Bug]"
            : item.category === "feature"
              ? "[Feature]"
              : "[Feedback]";
    const defaultLabels =
        item.category === "bug"
            ? "bug, feedback"
            : item.category === "feature"
              ? "enhancement, feedback"
              : "feedback";

    const defaultBody = [
        `### Feedback #${item.id}`,
        "",
        `- **Category**: ${formatFeedbackCategory(item.category)}`,
        `- **Submitted at**: ${item.created_at}`,
        "",
        "### Message",
        "",
        item.message,
    ].join("\n");

    return {
        title: `${prefix} ${trimmedSummary}`,
        body: defaultBody,
        labels: defaultLabels,
    };
}

watch(
    [open, () => props.target],
    ([isOpen, item]) => {
        if (isOpen && item) {
            const defaults = buildIssueDefaults(item);
            title.value = defaults.title;
            body.value = defaults.body;
            labelsText.value = defaults.labels;
            resolveAfter.value = false;
        }
    },
    { immediate: true },
);

function handleSubmit(): void {
    const trimmedTitle = title.value.trim();
    if (!trimmedTitle) {
        emit("update:error", "Title is required.");
        return;
    }
    const labels = labelsText.value
        .split(",")
        .map((label) => label.trim())
        .filter((label) => label.length > 0);
    emit("submit", {
        title: trimmedTitle,
        body: body.value,
        labels,
        resolveFeedback: resolveAfter.value,
    });
}
</script>

<template>
    <UModal
        v-model:open="open"
        :dismissible="!submitting"
        :close="{ disabled: submitting }"
        title="Create GitHub issue"
        :description="`Create an issue in ${issueRepo} linked to feedback #${target?.id ?? ''}.`"
    >
        <template #body>
            <div class="space-y-4">
                <UAlert
                    color="neutral"
                    variant="subtle"
                    icon="i-ph-globe"
                    :description="`Issues in ${issueRepo} are publicly visible. Remove any personal information, server/user details, or secrets from the body before creating.`"
                />

                <UAlert
                    v-if="error"
                    color="error"
                    variant="subtle"
                    icon="i-ph-warning-circle"
                    :description="error"
                />

                <div>
                    <label
                        for="feedback-issue-title"
                        class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                    >
                        Title
                    </label>
                    <UInput
                        id="feedback-issue-title"
                        v-model="title"
                        size="sm"
                        placeholder="Issue title"
                        class="w-full"
                        :disabled="submitting"
                    />
                </div>

                <div>
                    <label
                        for="feedback-issue-labels"
                        class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                    >
                        Labels (comma-separated)
                    </label>
                    <UInput
                        id="feedback-issue-labels"
                        v-model="labelsText"
                        size="sm"
                        placeholder="bug, feedback"
                        class="w-full"
                        :disabled="submitting"
                    />
                </div>

                <div>
                    <label
                        for="feedback-issue-body"
                        class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                    >
                        Body (Markdown)
                    </label>
                    <UTextarea
                        id="feedback-issue-body"
                        v-model="body"
                        size="sm"
                        :rows="8"
                        class="w-full font-mono text-[13px]"
                        :disabled="submitting"
                    />
                </div>

                <UCheckbox
                    v-if="target?.status === 'open'"
                    v-model="resolveAfter"
                    label="Mark feedback as resolved after creating issue"
                    :disabled="submitting"
                />
            </div>
        </template>

        <template #footer>
            <div class="flex w-full justify-end gap-2">
                <UButton
                    color="neutral"
                    variant="ghost"
                    size="sm"
                    label="Cancel"
                    :disabled="submitting"
                    @click="open = false"
                />
                <UButton
                    color="neutral"
                    variant="solid"
                    size="sm"
                    icon="i-ph-git-branch"
                    label="Create issue"
                    :loading="submitting"
                    @click="handleSubmit"
                />
            </div>
        </template>
    </UModal>
</template>
