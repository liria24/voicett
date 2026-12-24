<script setup lang="ts">
import type {
    SourceControlRepoSummary,
    SourceControlSnapshot,
} from "~~/shared/types/source-control";
import { formatNumber } from "~~/shared/utils/format";

import { checkDotClass } from "~/utils/source-control-styles";

defineProps<{
    repos: SourceControlRepoSummary[];
    selectedRepo: string;
    openSnapshot: SourceControlSnapshot | null;
    snapshotPending: boolean;
    errorMessage: string | null;
    alertCountByRepo: Map<string, number>;
    outdatedCountByRepo: Map<string, number> | null;
}>();

const emit = defineEmits<{
    selectRepo: [fullName: string];
}>();
</script>

<template>
    <!-- Fixed-geometry 3-repository overview & scope selector strip (zero CLS) -->
    <div
        class="grid grid-cols-1 gap-px overflow-hidden rounded-xl border border-neutral-200 bg-neutral-200 md:grid-cols-3 dark:border-neutral-800 dark:bg-neutral-800"
        role="region"
        aria-label="Monitored repositories"
    >
        <div
            v-for="repo in repos"
            :key="repo.full_name"
            class="group relative flex min-h-20.5 flex-col justify-between transition-colors duration-150"
            :class="
                selectedRepo === repo.full_name
                    ? 'bg-neutral-100 ring-1 ring-inset ring-neutral-900/15 dark:bg-neutral-900 dark:ring-white/20'
                    : 'bg-white hover:bg-neutral-50 dark:bg-neutral-950 dark:hover:bg-neutral-900/60'
            "
        >
            <button
                type="button"
                :aria-pressed="selectedRepo === repo.full_name"
                class="flex h-full w-full cursor-pointer flex-col justify-between p-4 pr-10 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-neutral-900 dark:focus-visible:ring-white"
                @click="emit('selectRepo', repo.full_name)"
            >
                <div class="flex min-w-0 items-center gap-2">
                    <span
                        class="h-2 w-2 shrink-0 rounded-full"
                        :class="
                            repo.error
                                ? 'bg-amber-500'
                                : openSnapshot?.configured
                                  ? checkDotClass(repo.latest_ci_state)
                                  : 'bg-neutral-300 dark:bg-neutral-700'
                        "
                    />
                    <span
                        class="truncate text-[14px] font-semibold text-neutral-950 dark:text-white"
                    >
                        {{ repo.name }}
                    </span>
                    <span
                        class="shrink-0 text-[13px]"
                        :class="
                            selectedRepo === repo.full_name
                                ? 'text-neutral-600 dark:text-neutral-300'
                                : 'text-neutral-500 dark:text-neutral-400'
                        "
                    >
                        {{ repo.owner }}
                    </span>
                    <span
                        v-if="selectedRepo === repo.full_name"
                        class="shrink-0 text-[13px] font-medium text-neutral-950 dark:text-white"
                    >
                        · Active
                    </span>
                </div>

                <p
                    class="mt-2 w-full truncate text-[13px] tabular-nums"
                    :class="
                        repo.error
                            ? 'text-amber-700 dark:text-amber-400'
                            : selectedRepo === repo.full_name
                              ? 'text-neutral-600 dark:text-neutral-300'
                              : 'text-neutral-500 dark:text-neutral-400'
                    "
                    :title="repo.error"
                >
                    <template v-if="snapshotPending"> Loading repository status... </template>
                    <template v-else-if="errorMessage && !openSnapshot">
                        Unable to load status
                    </template>
                    <template v-else-if="repo.error">
                        {{ repo.error }}
                    </template>
                    <template v-else-if="openSnapshot !== null && !openSnapshot.configured">
                        Not configured
                    </template>
                    <template v-else>
                        {{ formatNumber(repo.pull_request_count) }} PRs ·
                        {{ formatNumber(repo.issue_count) }} issues ·
                        {{ formatNumber(alertCountByRepo.get(repo.full_name.toLowerCase()) ?? 0) }}
                        alerts<template v-if="outdatedCountByRepo !== null">
                            ·
                            {{
                                formatNumber(
                                    outdatedCountByRepo.get(repo.full_name.toLowerCase()) ?? 0,
                                )
                            }}
                            updates
                        </template>
                    </template>
                </p>
            </button>

            <a
                :href="repo.url"
                target="_blank"
                rel="noopener noreferrer"
                class="absolute right-3 top-3 inline-flex items-center rounded p-1 text-neutral-500 transition-colors duration-150 hover:text-neutral-950 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-900 dark:text-neutral-400 dark:hover:text-white dark:focus-visible:ring-white"
                :aria-label="`Open ${repo.full_name} on GitHub`"
            >
                <UIcon name="i-ph-arrow-up-right" class="size-4" />
            </a>
        </div>
    </div>
</template>
