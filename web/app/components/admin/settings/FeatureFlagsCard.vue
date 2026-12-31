<script setup lang="ts">
import type { SegmentedOption } from "~~/shared/types/dashboard";
import type {
    AdminFeatureFlagsResponse,
    FeatureFlagItem,
    FeatureFlagUpdatePayload,
} from "~~/shared/types/voicett";

import { formatFeatureFlagSummary, isFeatureFlagLive } from "~/utils/feature-flag-status";

type FlagStatusFilter = "all" | "live" | "off";

const props = withDefaults(
    defineProps<{
        data: AdminFeatureFlagsResponse | null;
        loading: boolean;
        savingKey: string | null;
        resettingKey: string | null;
        syncVersion?: number;
        initialFlagKey?: string;
        errorMessage?: string | null;
        successMessage?: string | null;
    }>(),
    {
        syncVersion: 0,
        initialFlagKey: "",
        errorMessage: null,
        successMessage: null,
    },
);

const emit = defineEmits<{
    save: [key: string, payload: FeatureFlagUpdatePayload];
    reset: [key: string];
}>();

const flags = computed(() => props.data?.flags ?? []);
const searchQuery = ref("");
const statusFilter = ref<FlagStatusFilter>("all");
const selectedKey = ref<string>(props.initialFlagKey || "");

const liveCount = computed(() => flags.value.filter((f) => isFeatureFlagLive(f)).length);
const offCount = computed(() => Math.max(0, flags.value.length - liveCount.value));

const filterOptions = computed<readonly SegmentedOption<FlagStatusFilter>[]>(() => [
    { value: "all", label: `All ${flags.value.length}` },
    { value: "live", label: `Live ${liveCount.value}` },
    { value: "off", label: `Off ${offCount.value}` },
]);

const visibleFlags = computed<FeatureFlagItem[]>(() => {
    const q = searchQuery.value.trim().toLowerCase();
    return flags.value.filter((flag) => {
        const live = isFeatureFlagLive(flag);
        if (statusFilter.value === "live" && !live) {
            return false;
        }
        if (statusFilter.value === "off" && live) {
            return false;
        }
        if (
            q &&
            !flag.title.toLowerCase().includes(q) &&
            !flag.key.toLowerCase().includes(q) &&
            !flag.description.toLowerCase().includes(q)
        ) {
            return false;
        }
        return true;
    });
});

watch(
    () => props.initialFlagKey,
    (nextKey) => {
        if (nextKey && flags.value.some((f) => f.key === nextKey)) {
            selectedKey.value = nextKey;
        }
    },
);

watch(
    [flags, visibleFlags],
    ([allList, filteredList]) => {
        if (allList.length === 0) {
            selectedKey.value = "";
            return;
        }
        if (props.initialFlagKey && !selectedKey.value) {
            const matched = allList.find((f) => f.key === props.initialFlagKey);
            if (matched) {
                selectedKey.value = matched.key;
                return;
            }
        }
        if (filteredList.length > 0 && !filteredList.some((f) => f.key === selectedKey.value)) {
            selectedKey.value = filteredList[0]!.key;
            return;
        }
        if (!allList.some((f) => f.key === selectedKey.value)) {
            selectedKey.value = allList[0]!.key;
        }
    },
    { immediate: true },
);

const activeFlag = computed<FeatureFlagItem | null>(
    () =>
        visibleFlags.value.find((f) => f.key === selectedKey.value) ??
        visibleFlags.value[0] ??
        flags.value.find((f) => f.key === selectedKey.value) ??
        flags.value[0] ??
        null,
);

const flagSummaryLine = (flag: FeatureFlagItem): string =>
    formatFeatureFlagSummary(flag, "compact");
const isFlagLive = (flag: FeatureFlagItem): boolean => isFeatureFlagLive(flag);
const snapshotNowMs = computed<number | undefined>(() => {
    const raw = props.data?.timestamp;
    if (!raw) {
        return undefined;
    }
    const parsed = Date.parse(raw);
    return Number.isFinite(parsed) ? parsed : undefined;
});
</script>

<template>
    <div class="flex flex-1 flex-col">
        <div
            v-if="props.errorMessage || props.successMessage"
            class="border-b border-neutral-200 px-5 py-3 sm:px-6 dark:border-neutral-800"
        >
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
        </div>

        <div v-if="props.loading && !props.data" class="space-y-4 p-5 sm:p-6" aria-hidden="true">
            <USkeleton class="h-6 w-52 rounded-lg" />
            <USkeleton class="h-10 w-full rounded-lg" />
            <USkeleton class="h-24 w-full rounded-lg" />
        </div>

        <AdminEmptyState
            v-else-if="!activeFlag"
            description="No runtime feature flags available."
            padding-class="py-12"
        />

        <!-- Scalable Master-Detail Flag Workspace -->
        <div
            v-else
            class="grid flex-1 grid-cols-1 lg:grid-cols-[18rem_minmax(0,1fr)] lg:divide-x lg:divide-neutral-200 dark:lg:divide-neutral-800"
        >
            <div
                aria-label="Feature flags list"
                class="flex flex-col border-b border-neutral-200 bg-neutral-50/40 lg:border-b-0 dark:border-neutral-800 dark:bg-neutral-900/20"
            >
                <div
                    class="space-y-2.5 border-b border-neutral-200 px-5 py-4 sm:px-6 dark:border-neutral-800"
                >
                    <UInput
                        v-model="searchQuery"
                        type="search"
                        size="sm"
                        color="neutral"
                        variant="outline"
                        icon="i-ph-magnifying-glass"
                        :placeholder="`Filter ${flags.length} ${flags.length === 1 ? 'flag' : 'flags'}...`"
                        aria-label="Filter feature flags"
                        class="w-full"
                    />
                    <InlineSwitch
                        v-model="statusFilter"
                        :options="filterOptions"
                        label="Filter flags by status"
                        mono
                    />
                </div>

                <div
                    v-if="visibleFlags.length === 0"
                    class="px-5 py-8 text-[13px]/5 text-neutral-500 sm:px-6 dark:text-neutral-400"
                >
                    No matching feature flags.
                </div>

                <div
                    v-else
                    role="list"
                    class="divide-y divide-neutral-200/70 dark:divide-neutral-800/80"
                >
                    <button
                        v-for="flag in visibleFlags"
                        :key="flag.key"
                        type="button"
                        role="listitem"
                        :aria-current="flag.key === activeFlag.key ? 'true' : undefined"
                        class="flex w-full cursor-pointer flex-col gap-1 px-5 py-3.5 text-left transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 sm:px-6 dark:focus-visible:outline-white"
                        :class="
                            flag.key === activeFlag.key
                                ? 'bg-neutral-100/90 dark:bg-neutral-900'
                                : 'hover:bg-neutral-50 dark:hover:bg-neutral-900/50'
                        "
                        @click="selectedKey = flag.key"
                    >
                        <div class="flex w-full items-center justify-between gap-2">
                            <span
                                class="truncate text-[13px]/5 font-semibold text-neutral-950 dark:text-white"
                            >
                                {{ flag.title }}
                            </span>
                            <span
                                class="size-1.5 shrink-0 rounded-full"
                                :class="
                                    isFlagLive(flag)
                                        ? 'bg-emerald-500'
                                        : 'bg-neutral-300 dark:bg-neutral-700'
                                "
                                :title="isFlagLive(flag) ? 'Live' : 'Off'"
                                aria-hidden="true"
                            />
                        </div>
                        <div class="flex w-full items-baseline justify-between gap-2">
                            <span
                                class="font-mono truncate text-[11.5px]/4 text-neutral-500 dark:text-neutral-400"
                            >
                                {{ flag.key }}
                            </span>
                            <span
                                class="font-mono shrink-0 text-[11.5px]/4 tabular-nums text-neutral-600 dark:text-neutral-300"
                            >
                                {{ flagSummaryLine(flag) }}
                            </span>
                        </div>
                    </button>
                </div>
            </div>

            <AdminSettingsFeatureFlagItemForm
                :key="activeFlag.key"
                :flag="activeFlag"
                :saving="props.savingKey === activeFlag.key"
                :resetting="props.resettingKey === activeFlag.key"
                :sync-version="props.syncVersion"
                :snapshot-now-ms="snapshotNowMs"
                @save="emit('save', activeFlag.key, $event)"
                @reset="emit('reset', activeFlag.key)"
            />
        </div>
    </div>
</template>
