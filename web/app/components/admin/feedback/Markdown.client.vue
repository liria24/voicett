<script setup lang="ts">
import { MarkdownDocument } from "@comark/vue/components/MarkdownDocument";
import type { MarkdownDocument as ComarkDocument } from "comark/core";

import {
    FEEDBACK_MARKDOWN_COMPONENTS,
    parseFeedbackMarkdown,
} from "~/utils/feedback-markdown-renderer.client";

const props = defineProps<{
    content: string;
}>();

const parsedDoc = shallowRef<ComarkDocument | null>(null);
const renderFailed = ref(false);
let parseSeq = 0;

onErrorCaptured(() => {
    renderFailed.value = true;
    return false;
});

watch(
    () => props.content,
    async (nextContent) => {
        const seq = ++parseSeq;
        renderFailed.value = false;
        try {
            const nextDoc = await parseFeedbackMarkdown(nextContent);
            if (seq !== parseSeq) {
                return;
            }
            parsedDoc.value = nextDoc;
        } catch {
            if (seq !== parseSeq) {
                return;
            }
            parsedDoc.value = null;
            renderFailed.value = true;
        }
    },
    { immediate: true },
);
</script>

<template>
    <div class="voicett-feedback-markdown min-w-0">
        <p
            v-if="renderFailed || !parsedDoc"
            class="whitespace-pre-wrap wrap-break-word text-[14px] leading-relaxed text-neutral-900 dark:text-neutral-100"
        >
            {{ props.content }}
        </p>
        <Suspense v-else>
            <MarkdownDocument :value="parsedDoc" :components="FEEDBACK_MARKDOWN_COMPONENTS" />
            <template #fallback>
                <p
                    class="whitespace-pre-wrap wrap-break-word text-[14px] leading-relaxed text-neutral-900 dark:text-neutral-100"
                >
                    {{ props.content }}
                </p>
            </template>
        </Suspense>
    </div>
</template>
