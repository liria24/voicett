<script setup lang="ts">
import {
    buildPolicyChangelogTemplate,
    defaultPolicyEffectiveDateIso,
    isValidPolicyEffectiveDateIso,
    POLICY_CHANGELOG_TEMPLATES,
} from "~~/shared/utils/changelog-templates";
import type {
    ChangelogTemplatePayload,
    PolicyChangelogTemplateId,
} from "~~/shared/utils/changelog-templates";
import { extractChangelogLeadParagraph } from "~~/shared/utils/changelog-text";

const props = defineProps<{
    open: boolean;
    hasExistingContent: boolean;
}>();

const emit = defineEmits<{
    "update:open": [value: boolean];
    apply: [payload: ChangelogTemplatePayload];
}>();

const selectedPresetId = ref<PolicyChangelogTemplateId>("legal_both_material");
const effectiveDate = ref<string>(defaultPolicyEffectiveDateIso());
const hasValidDate = computed(() => isValidPolicyEffectiveDateIso(effectiveDate.value));

const previewPayload = computed(() => {
    const origin = import.meta.client ? window.location.origin : undefined;
    return buildPolicyChangelogTemplate(selectedPresetId.value, effectiveDate.value, origin);
});

const previewLeadJa = computed(() => extractChangelogLeadParagraph(previewPayload.value.bodyJa));

watch(
    () => props.open,
    (isOpen) => {
        if (isOpen && !effectiveDate.value) {
            effectiveDate.value = defaultPolicyEffectiveDateIso();
        }
    },
);

function handleApply(): void {
    if (!hasValidDate.value) {
        return;
    }
    emit("apply", previewPayload.value);
    emit("update:open", false);
}
</script>

<template>
    <UModal
        :open="open"
        title="Use template"
        description="Pre-fills a Civil Code §548-4 policy update announcement (JA & EN), Announcement category, and Discord /join setting."
        :ui="{ content: 'max-w-lg' }"
        @update:open="emit('update:open', $event)"
    >
        <template #body>
            <div class="space-y-4">
                <fieldset class="space-y-2">
                    <legend
                        class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                    >
                        Template
                    </legend>
                    <div role="radiogroup" aria-label="Policy notice template" class="space-y-2">
                        <button
                            v-for="preset in POLICY_CHANGELOG_TEMPLATES"
                            :key="preset.id"
                            type="button"
                            role="radio"
                            :aria-checked="selectedPresetId === preset.id"
                            class="flex w-full cursor-pointer items-start justify-between gap-3 rounded-lg border p-3 text-left transition-colors duration-150 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                            :class="
                                selectedPresetId === preset.id
                                    ? 'border-neutral-900 bg-neutral-50 dark:border-neutral-100 dark:bg-neutral-900'
                                    : 'border-neutral-200 hover:border-neutral-400 dark:border-neutral-800 dark:hover:border-neutral-600'
                            "
                            @click="selectedPresetId = preset.id"
                        >
                            <div class="min-w-0">
                                <div class="flex flex-wrap items-center gap-2">
                                    <span
                                        class="text-[13px]/5 font-semibold text-neutral-950 dark:text-white"
                                    >
                                        {{ preset.label }}
                                    </span>
                                    <span
                                        class="font-id rounded border border-neutral-300 px-1.5 py-0.5 text-[11px]/3.5 text-neutral-600 dark:border-neutral-700 dark:text-neutral-400"
                                    >
                                        {{ preset.joinBadge }}
                                    </span>
                                </div>
                                <p
                                    class="mt-0.5 text-[12px]/4 text-neutral-600 dark:text-neutral-400"
                                >
                                    {{ preset.labelJa }}
                                </p>
                                <p
                                    class="mt-1 text-[12px]/4.5 text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ preset.description }}
                                </p>
                            </div>
                            <span
                                aria-hidden="true"
                                class="mt-0.5 shrink-0 text-[12px]/4"
                                :class="
                                    selectedPresetId === preset.id
                                        ? 'text-neutral-950 dark:text-white'
                                        : 'text-neutral-400 dark:text-neutral-600'
                                "
                            >
                                {{ selectedPresetId === preset.id ? "●" : "○" }}
                            </span>
                        </button>
                    </div>
                </fieldset>

                <div>
                    <label
                        for="policy-tpl-effective-date"
                        class="mb-1.5 block text-[13px]/5 font-medium text-neutral-700 dark:text-neutral-300"
                    >
                        Effective date
                        <span class="font-normal text-neutral-500 dark:text-neutral-400">
                            (inserted into both JA &amp; EN copy)
                        </span>
                    </label>
                    <UInput
                        id="policy-tpl-effective-date"
                        v-model="effectiveDate"
                        type="date"
                        size="sm"
                        class="font-id w-full sm:max-w-52"
                    />
                </div>

                <div
                    class="rounded-lg border border-neutral-200 bg-neutral-50/70 p-3 text-[12px]/4.5 dark:border-neutral-800 dark:bg-neutral-900/50"
                >
                    <p class="text-micro text-neutral-500 dark:text-neutral-400">
                        Generated preview
                    </p>
                    <p class="mt-1 font-medium text-neutral-950 dark:text-white">
                        {{ previewPayload.titleJa }}
                    </p>
                    <p class="mt-1 text-neutral-600 dark:text-neutral-400">
                        {{ previewLeadJa }}
                    </p>
                </div>

                <UAlert
                    v-if="hasExistingContent"
                    color="warning"
                    variant="subtle"
                    icon="i-ph-warning"
                    description="Applying this template will replace the current title and release notes in the editor."
                />
            </div>
        </template>

        <template #footer>
            <div class="flex w-full items-center justify-end gap-2">
                <UButton
                    color="neutral"
                    variant="outline"
                    size="sm"
                    label="Cancel"
                    @click="emit('update:open', false)"
                />
                <UButton
                    color="primary"
                    variant="solid"
                    size="sm"
                    label="Apply template"
                    :disabled="!hasValidDate"
                    @click="handleApply"
                />
            </div>
        </template>
    </UModal>
</template>
