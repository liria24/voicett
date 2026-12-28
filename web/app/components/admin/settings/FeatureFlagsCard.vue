<script setup lang="ts">
import type { AdminFeatureFlagsResponse, FeatureFlagUpdatePayload } from "~~/shared/types/voicett";

const props = withDefaults(
    defineProps<{
        data: AdminFeatureFlagsResponse | null;
        loading: boolean;
        savingKey: string | null;
        resettingKey: string | null;
        syncVersion?: number;
        errorMessage?: string | null;
        successMessage?: string | null;
    }>(),
    {
        syncVersion: 0,
        errorMessage: null,
        successMessage: null,
    },
);

const emit = defineEmits<{
    save: [key: string, payload: FeatureFlagUpdatePayload];
    reset: [key: string];
}>();
</script>

<template>
    <AdminCard
        title="Feature flags"
        micro-subtitle="Runtime rollout"
        :meta="
            props.data
                ? `${props.data.flags.length} flag${props.data.flags.length === 1 ? '' : 's'}`
                : '-'
        "
    >
        <div class="space-y-4">
            <UAlert
                v-if="props.errorMessage"
                color="error"
                variant="subtle"
                icon="i-ph-warning-circle"
                :description="props.errorMessage"
            />

            <UAlert
                v-else-if="props.successMessage"
                color="success"
                variant="subtle"
                icon="i-ph-check-circle"
                :description="props.successMessage"
            />

            <div v-if="props.loading && !props.data" class="space-y-4" aria-hidden="true">
                <USkeleton class="h-6 w-52 rounded-lg" />
                <USkeleton class="h-10 w-full rounded-lg" />
                <USkeleton class="h-24 w-full rounded-lg" />
            </div>

            <AdminEmptyState
                v-else-if="!props.data || props.data.flags.length === 0"
                description="No runtime feature flags available."
                padding-class="py-6"
            />

            <div v-else class="divide-y divide-neutral-200 dark:divide-neutral-800">
                <AdminSettingsFeatureFlagItemForm
                    v-for="flag in props.data.flags"
                    :key="flag.key"
                    :flag="flag"
                    :saving="props.savingKey === flag.key"
                    :resetting="props.resettingKey === flag.key"
                    :sync-version="props.syncVersion"
                    @save="emit('save', flag.key, $event)"
                    @reset="emit('reset', flag.key)"
                />
            </div>
        </div>
    </AdminCard>
</template>
