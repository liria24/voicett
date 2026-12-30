<script setup lang="ts">
import type { ChangelogWorkflowRun } from "~~/shared/types/voicett";
import { formatDateTime } from "~~/shared/utils/format";

const props = defineProps<{
    run: ChangelogWorkflowRun;
    timeZone: string;
}>();

const emit = defineEmits<{
    retry: [];
}>();

const isActive = computed(
    () =>
        props.run.status === "queued" ||
        props.run.status === "in_progress" ||
        props.run.status === "requested",
);

const title = computed(() =>
    isActive.value
        ? `Draft generation in progress (#${props.run.run_number})`
        : `Draft generation failed (#${props.run.run_number})`,
);

const description = computed(() =>
    isActive.value
        ? `${props.run.display_title} · started ${formatDateTime(props.run.created_at, props.timeZone)}`
        : `${props.run.display_title} (${props.run.conclusion}) · ${formatDateTime(props.run.updated_at, props.timeZone)}. No fallback draft was created.`,
);
</script>

<template>
    <AdminFlushBanner
        :tone="isActive ? 'warning' : 'error'"
        role="status"
        :icon="isActive ? 'i-ph-spinner-gap' : 'i-ph-warning-circle'"
        :spin-icon="isActive"
        :title="title"
        :description="description"
    >
        <template #actions>
            <UButton
                :to="run.html_url"
                target="_blank"
                external
                color="neutral"
                variant="outline"
                size="xs"
                trailing-icon="i-ph-arrow-up-right"
                label="Actions log"
            />
            <UButton
                v-if="!isActive"
                color="primary"
                variant="solid"
                size="xs"
                icon="i-ph-arrow-counter-clockwise"
                label="Retry"
                @click="emit('retry')"
            />
        </template>
    </AdminFlushBanner>
</template>
