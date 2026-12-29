<script setup lang="ts">
import type { SecurityKnownOriginItem } from "~~/shared/types/security";
import { formatRelativeTime } from "~~/shared/utils/format";

defineProps<{
    origins: SecurityKnownOriginItem[];
    busyKeys: ReadonlySet<string>;
    snapshotNowMs?: number;
    emptyDescription?: string;
}>();

const emit = defineEmits<{
    mutateOrigin: [origin: SecurityKnownOriginItem, action: "trust" | "untrust" | "delete"];
}>();

const confirmDeleteKey = ref<string | null>(null);

function originKey(origin: SecurityKnownOriginItem): string {
    return `${origin.kind}:${origin.value}`;
}

function handleConfirmDelete(origin: SecurityKnownOriginItem): void {
    confirmDeleteKey.value = null;
    emit("mutateOrigin", origin, "delete");
}
</script>

<template>
    <AdminEmptyState
        v-if="origins.length === 0"
        figure="dish"
        figure-label="No learned origins"
        :description="emptyDescription || 'No learned origins yet.'"
        padding-class="py-12 px-4"
    />

    <div v-else class="px-4 py-3 sm:px-6">
        <AdminTable>
            <thead>
                <tr>
                    <th class="pr-4">Kind</th>
                    <th class="pr-4">Value</th>
                    <th class="pr-4">Seen</th>
                    <th class="pr-4">Status</th>
                    <th class="text-right">Action</th>
                </tr>
            </thead>
            <tbody>
                <tr v-for="origin in origins" :key="originKey(origin)">
                    <td
                        class="font-id whitespace-nowrap py-3 pr-4 text-[12px]/5 text-neutral-600 dark:text-neutral-300"
                    >
                        {{ origin.kind }}
                    </td>
                    <td
                        class="font-id max-w-xs truncate py-3 pr-4 text-[12px]/5 text-neutral-950 dark:text-white"
                        :title="origin.value"
                    >
                        {{ origin.value }}
                    </td>
                    <td
                        class="whitespace-nowrap py-3 pr-4 text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ origin.seen_count }}x ·
                        {{ formatRelativeTime(origin.last_seen_at, snapshotNowMs) }}
                    </td>
                    <td class="whitespace-nowrap py-3 pr-4 text-[13px]/5">
                        <span class="inline-flex items-center gap-1.5">
                            <span
                                class="size-1.5 rounded-full"
                                :class="
                                    origin.trusted
                                        ? 'bg-emerald-500'
                                        : 'bg-neutral-400 dark:bg-neutral-600'
                                "
                            />
                            <span
                                :class="
                                    origin.trusted
                                        ? 'font-medium text-neutral-950 dark:text-white'
                                        : 'text-neutral-500 dark:text-neutral-400'
                                "
                            >
                                {{ origin.trusted ? "Trusted" : "Observed" }}
                            </span>
                        </span>
                    </td>
                    <td class="whitespace-nowrap py-3 text-right">
                        <div class="-me-2 inline-flex items-center gap-1.5">
                            <template v-if="confirmDeleteKey === originKey(origin)">
                                <UButton
                                    color="error"
                                    variant="solid"
                                    size="xs"
                                    label="Confirm remove"
                                    :loading="busyKeys.has(originKey(origin))"
                                    @click="handleConfirmDelete(origin)"
                                />
                                <UButton
                                    color="neutral"
                                    variant="ghost"
                                    size="xs"
                                    label="Keep"
                                    :disabled="busyKeys.has(originKey(origin))"
                                    @click="confirmDeleteKey = null"
                                />
                            </template>
                            <template v-else>
                                <UButton
                                    color="neutral"
                                    variant="ghost"
                                    size="xs"
                                    :label="origin.trusted ? 'Untrust' : 'Trust'"
                                    :loading="busyKeys.has(originKey(origin))"
                                    @click="
                                        emit(
                                            'mutateOrigin',
                                            origin,
                                            origin.trusted ? 'untrust' : 'trust',
                                        )
                                    "
                                />
                                <UButton
                                    color="neutral"
                                    variant="ghost"
                                    size="xs"
                                    label="Remove"
                                    :disabled="busyKeys.has(originKey(origin))"
                                    @click="confirmDeleteKey = originKey(origin)"
                                />
                            </template>
                        </div>
                    </td>
                </tr>
            </tbody>
        </AdminTable>
    </div>
</template>
