<script setup lang="ts">
import type {
    AdminFeatureFlagsResponse,
    FeatureFlagItem,
    FeatureFlagUpdatePayload,
} from "~~/shared/types/voicett";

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

const flags = computed(() => props.data?.flags ?? []);
const selectedKey = ref<string>("");

watch(
    flags,
    (list) => {
        if (list.length === 0) {
            selectedKey.value = "";
            return;
        }
        if (!list.some((f) => f.key === selectedKey.value)) {
            selectedKey.value = list[0]!.key;
        }
    },
    { immediate: true },
);

const activeFlag = computed<FeatureFlagItem | null>(
    () => flags.value.find((f) => f.key === selectedKey.value) ?? flags.value[0] ?? null,
);

function flagSummaryLine(flag: FeatureFlagItem): string {
    if (!flag.runtime_gate_active) {
        return "Host gate off";
    }
    if (!flag.config.enabled) {
        return "Paused";
    }
    const overrides =
        Object.keys(flag.config.guild_overrides ?? {}).length +
        Object.keys(flag.config.user_overrides ?? {}).length;
    return overrides > 0
        ? `${flag.config.rollout_percent}% ${flag.config.rollout_scope} · ${overrides} ovr`
        : `${flag.config.rollout_percent}% ${flag.config.rollout_scope}`;
}

function isFlagLive(flag: FeatureFlagItem): boolean {
    if (!flag.runtime_gate_active || !flag.config.enabled) {
        return false;
    }
    return (
        flag.config.rollout_percent > 0 ||
        Object.values(flag.config.guild_overrides ?? {}).some(Boolean) ||
        Object.values(flag.config.user_overrides ?? {}).some(Boolean)
    );
}
</script>

<template>
    <div class="flex flex-1 flex-col">
        <div
            v-if="props.errorMessage || props.successMessage"
            class="border-b border-neutral-200 px-4 py-3 sm:px-6 dark:border-neutral-800"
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

        <div v-if="props.loading && !props.data" class="space-y-4 p-4 sm:p-6" aria-hidden="true">
            <USkeleton class="h-6 w-52 rounded-lg" />
            <USkeleton class="h-10 w-full rounded-lg" />
            <USkeleton class="h-24 w-full rounded-lg" />
        </div>

        <AdminEmptyState
            v-else-if="!activeFlag"
            description="No runtime feature flags available."
            padding-class="py-12"
        />

        <!-- Adaptive layout: 2-column inspector when single flag; left flag rail when multiple -->
        <div
            v-else-if="flags.length === 1"
            class="grid flex-1 grid-cols-1 xl:grid-cols-[minmax(0,1fr)_22rem] xl:divide-x xl:divide-neutral-200 dark:xl:divide-neutral-800"
        >
            <AdminSettingsFeatureFlagItemForm
                :key="activeFlag.key"
                :flag="activeFlag"
                :saving="props.savingKey === activeFlag.key"
                :resetting="props.resettingKey === activeFlag.key"
                :sync-version="props.syncVersion"
                @save="emit('save', activeFlag.key, $event)"
                @reset="emit('reset', activeFlag.key)"
            />

            <div
                class="border-t border-neutral-200 bg-neutral-50/50 p-4 sm:p-6 xl:border-t-0 dark:border-neutral-800 dark:bg-neutral-900/30"
            >
                <div class="xl:sticky xl:top-6">
                    <p class="text-micro mb-3 text-neutral-500 dark:text-neutral-400">
                        Evaluation pipeline
                    </p>
                    <ol class="space-y-2.5 text-[13px]/5 text-neutral-600 dark:text-neutral-400">
                        <li class="flex items-start gap-2.5">
                            <span
                                class="text-micro mt-0.5 inline-flex size-5 shrink-0 items-center justify-center rounded-full border border-neutral-200 bg-white text-[11px] text-neutral-700 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-300"
                            >
                                1
                            </span>
                            <span>
                                <strong class="font-medium text-neutral-900 dark:text-neutral-100">
                                    Host gate &amp; master switch
                                </strong>
                                immediately disables the flag across all guilds and users when off.
                            </span>
                        </li>
                        <li class="flex items-start gap-2.5">
                            <span
                                class="text-micro mt-0.5 inline-flex size-5 shrink-0 items-center justify-center rounded-full border border-neutral-200 bg-white text-[11px] text-neutral-700 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-300"
                            >
                                2
                            </span>
                            <span>
                                <strong class="font-medium text-neutral-900 dark:text-neutral-100">
                                    User overrides
                                </strong>
                                take highest priority over guild overrides and percentage rollout.
                            </span>
                        </li>
                        <li class="flex items-start gap-2.5">
                            <span
                                class="text-micro mt-0.5 inline-flex size-5 shrink-0 items-center justify-center rounded-full border border-neutral-200 bg-white text-[11px] text-neutral-700 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-300"
                            >
                                3
                            </span>
                            <span>
                                <strong class="font-medium text-neutral-900 dark:text-neutral-100">
                                    Guild overrides
                                </strong>
                                allow or deny an entire server regardless of rollout percentage.
                            </span>
                        </li>
                        <li class="flex items-start gap-2.5">
                            <span
                                class="text-micro mt-0.5 inline-flex size-5 shrink-0 items-center justify-center rounded-full border border-neutral-200 bg-white text-[11px] text-neutral-700 dark:border-neutral-800 dark:bg-neutral-950 dark:text-neutral-300"
                            >
                                4
                            </span>
                            <span>
                                <strong class="font-medium text-neutral-900 dark:text-neutral-100">
                                    Percentage rollout
                                </strong>
                                assigns sticky buckets via SHA-256 (0% adds zero hot-path overhead).
                            </span>
                        </li>
                    </ol>
                </div>
            </div>
        </div>

        <div
            v-else
            class="grid flex-1 grid-cols-1 lg:grid-cols-[17rem_minmax(0,1fr)] lg:divide-x lg:divide-neutral-200 dark:lg:divide-neutral-800"
        >
            <div
                class="border-b border-neutral-200 bg-neutral-50/40 lg:border-b-0 dark:border-neutral-800 dark:bg-neutral-900/20"
            >
                <div class="divide-y divide-neutral-200/70 dark:divide-neutral-800/80">
                    <button
                        v-for="flag in flags"
                        :key="flag.key"
                        type="button"
                        class="flex w-full cursor-pointer flex-col gap-1 px-4 py-3 text-left transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:focus-visible:outline-white"
                        :class="
                            flag.key === activeFlag.key
                                ? 'bg-neutral-100/90 dark:bg-neutral-900'
                                : 'hover:bg-neutral-50 dark:hover:bg-neutral-900/50'
                        "
                        @click="selectedKey = flag.key"
                    >
                        <div class="flex items-center justify-between gap-2">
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
                                aria-hidden="true"
                            />
                        </div>
                        <span
                            class="text-[12px]/4 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ flagSummaryLine(flag) }}
                        </span>
                    </button>
                </div>
            </div>

            <AdminSettingsFeatureFlagItemForm
                :key="activeFlag.key"
                :flag="activeFlag"
                :saving="props.savingKey === activeFlag.key"
                :resetting="props.resettingKey === activeFlag.key"
                :sync-version="props.syncVersion"
                @save="emit('save', activeFlag.key, $event)"
                @reset="emit('reset', activeFlag.key)"
            />
        </div>
    </div>
</template>
