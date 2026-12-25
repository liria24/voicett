<script setup lang="ts">
import type {
    CloudflareInfraSnapshot,
    InfraScope,
    RailwayInfraSnapshot,
} from "~~/shared/types/infra";
import {
    formatBytes,
    formatDeploymentStatus,
    formatNumber,
    formatRelativeTime,
} from "~~/shared/utils/format";

import { deploymentStatusDotClass } from "~/utils/infra-styles";

const props = defineProps<{
    core: RailwayInfraSnapshot | null;
    web: CloudflareInfraSnapshot | null;
    selectedScope: InfraScope;
    pending: boolean;
    errorMessage: string | null;
    snapshotNowMs?: number;
}>();

const emit = defineEmits<{
    selectPlatform: [platform: "core" | "web"];
}>();

const coreDotClass = computed(() => {
    if (!props.core) {
        return "bg-neutral-300 dark:bg-neutral-700";
    }
    if (!props.core.configured) {
        return "bg-neutral-300 dark:bg-neutral-700";
    }
    if (props.core.error && !props.core.available) {
        return "bg-amber-500";
    }
    return deploymentStatusDotClass(props.core.latest_deployment?.status);
});

const coreSummaryLine = computed(() => {
    if (props.pending) {
        return "Loading Railway status...";
    }
    if (props.errorMessage && !props.core) {
        return "Unable to load status";
    }
    const c = props.core;
    if (!c) {
        return "Loading Railway status...";
    }
    if (!c.configured) {
        return "Not configured";
    }
    if (c.error && !c.available) {
        return c.error;
    }

    const parts: string[] = [];
    if (c.latest_deployment) {
        parts.push(formatDeploymentStatus(c.latest_deployment.status));
    }
    if (c.latest_deployment?.commit_hash) {
        parts.push(c.latest_deployment.commit_hash.slice(0, 7));
    }
    if (c.latest_deployment?.created_at) {
        parts.push(formatRelativeTime(c.latest_deployment.created_at, props.snapshotNowMs));
    }
    const running = c.service?.running_instances.filter(
        (i) => i.status.toUpperCase() === "RUNNING",
    ).length;
    if (typeof running === "number" && c.service && c.service.running_instances.length > 0) {
        parts.push(`${running}/${c.service.running_instances.length} running`);
    }
    if (c.volume) {
        parts.push(
            `Vol ${formatNumber(c.volume.current_size_mb)}/${formatNumber(c.volume.size_mb)} MB`,
        );
    }
    return parts.join(" · ") || "Connected";
});

const webDotClass = computed(() => {
    if (!props.web) {
        return "bg-neutral-300 dark:bg-neutral-700";
    }
    if (!props.web.configured) {
        return "bg-neutral-300 dark:bg-neutral-700";
    }
    if (props.web.error && !props.web.available) {
        return "bg-amber-500";
    }
    return "bg-emerald-500";
});

const webSummaryLine = computed(() => {
    if (props.pending) {
        return "Loading Cloudflare status...";
    }
    if (props.errorMessage && !props.web) {
        return "Unable to load status";
    }
    const w = props.web;
    if (!w) {
        return "Loading Cloudflare status...";
    }
    if (!w.configured) {
        return `${w.script_name} · Edge worker · API token unset`;
    }
    if (w.error && !w.available) {
        return w.error;
    }

    const parts: string[] = [w.plan === "paid" ? "Paid" : "Free"];
    if (w.placement_mode) {
        parts.push(w.placement_mode === "smart" ? "Smart Placement" : w.placement_mode);
    }
    if (w.d1) {
        parts.push(`D1 ${formatBytes(w.d1.database_size_bytes)}`);
    }
    if (w.cron_schedules.length > 0) {
        parts.push(`${w.cron_schedules.length} cron`);
    }
    if (w.latest_deployment?.created_at) {
        parts.push(formatRelativeTime(w.latest_deployment.created_at, props.snapshotNowMs));
    }
    return parts.join(" · ");
});
</script>

<template>
    <div
        class="grid grid-cols-1 gap-px overflow-hidden rounded-xl border border-neutral-200 bg-neutral-200 md:grid-cols-2 dark:border-neutral-800 dark:bg-neutral-800"
        role="region"
        aria-label="Monitored platforms"
    >
        <!-- Core · Railway -->
        <div
            class="group relative flex min-h-22 flex-col justify-between transition-colors"
            :class="
                selectedScope === 'core'
                    ? 'bg-neutral-100 ring-1 ring-inset ring-neutral-900/15 dark:bg-neutral-900 dark:ring-white/20'
                    : 'bg-white hover:bg-neutral-50 dark:bg-neutral-950 dark:hover:bg-neutral-900/60'
            "
        >
            <button
                type="button"
                :aria-pressed="selectedScope === 'core'"
                class="flex h-full w-full cursor-pointer flex-col justify-between p-4 pe-11 text-left focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 sm:p-5 sm:pe-11 dark:focus-visible:outline-white"
                @click="emit('selectPlatform', 'core')"
            >
                <div class="flex min-w-0 items-center gap-2">
                    <span class="size-2 shrink-0 rounded-full" :class="coreDotClass" />
                    <span
                        class="truncate text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                    >
                        Core
                    </span>
                    <span
                        class="shrink-0 text-[13px]/5"
                        :class="
                            selectedScope === 'core'
                                ? 'text-neutral-600 dark:text-neutral-300'
                                : 'text-neutral-500 dark:text-neutral-400'
                        "
                    >
                        Railway{{ core?.service ? ` · ${core.service.service_name}` : "" }}
                    </span>
                    <span
                        v-if="selectedScope === 'core'"
                        class="shrink-0 text-[13px]/5 font-medium text-neutral-950 dark:text-white"
                    >
                        · Active
                    </span>
                </div>

                <p
                    class="mt-2.5 w-full truncate text-[13px]/5 tabular-nums"
                    :class="
                        core?.error && !core.available
                            ? 'text-amber-700 dark:text-amber-400'
                            : selectedScope === 'core'
                              ? 'text-neutral-600 dark:text-neutral-300'
                              : 'text-neutral-500 dark:text-neutral-400'
                    "
                    :title="coreSummaryLine"
                >
                    {{ coreSummaryLine }}
                </p>
            </button>

            <a
                v-if="core?.dashboard_url"
                :href="core.dashboard_url"
                target="_blank"
                rel="noopener noreferrer"
                class="touch-target absolute inset-e-3.5 top-3.5 inline-flex items-center rounded p-1 text-neutral-500 transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:hover:text-white dark:focus-visible:outline-white"
                aria-label="Open Core service on Railway"
            >
                <UIcon name="i-ph-arrow-up-right" class="size-4" />
            </a>
        </div>

        <!-- Web · Cloudflare -->
        <div
            class="group relative flex min-h-22 flex-col justify-between transition-colors"
            :class="
                selectedScope === 'web'
                    ? 'bg-neutral-100 ring-1 ring-inset ring-neutral-900/15 dark:bg-neutral-900 dark:ring-white/20'
                    : 'bg-white hover:bg-neutral-50 dark:bg-neutral-950 dark:hover:bg-neutral-900/60'
            "
        >
            <button
                type="button"
                :aria-pressed="selectedScope === 'web'"
                class="flex h-full w-full cursor-pointer flex-col justify-between p-4 pe-11 text-left focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 sm:p-5 sm:pe-11 dark:focus-visible:outline-white"
                @click="emit('selectPlatform', 'web')"
            >
                <div class="flex min-w-0 items-center gap-2">
                    <span class="size-2 shrink-0 rounded-full" :class="webDotClass" />
                    <span
                        class="truncate text-[14px]/5 font-semibold text-neutral-950 dark:text-white"
                    >
                        Web
                    </span>
                    <span
                        class="shrink-0 text-[13px]/5"
                        :class="
                            selectedScope === 'web'
                                ? 'text-neutral-600 dark:text-neutral-300'
                                : 'text-neutral-500 dark:text-neutral-400'
                        "
                    >
                        Cloudflare{{ web ? ` · ${web.script_name}` : "" }}
                    </span>
                    <span
                        v-if="selectedScope === 'web'"
                        class="shrink-0 text-[13px]/5 font-medium text-neutral-950 dark:text-white"
                    >
                        · Active
                    </span>
                </div>

                <p
                    class="mt-2.5 w-full truncate text-[13px]/5 tabular-nums"
                    :class="
                        web?.error && !web.available
                            ? 'text-amber-700 dark:text-amber-400'
                            : selectedScope === 'web'
                              ? 'text-neutral-600 dark:text-neutral-300'
                              : 'text-neutral-500 dark:text-neutral-400'
                    "
                    :title="webSummaryLine"
                >
                    {{ webSummaryLine }}
                </p>
            </button>

            <a
                v-if="web?.dashboard_url"
                :href="web.dashboard_url"
                target="_blank"
                rel="noopener noreferrer"
                class="touch-target absolute inset-e-3.5 top-3.5 inline-flex items-center rounded p-1 text-neutral-500 transition-colors hover:text-neutral-950 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-neutral-950 dark:text-neutral-400 dark:hover:text-white dark:focus-visible:outline-white"
                aria-label="Open Web worker on Cloudflare"
            >
                <UIcon name="i-ph-arrow-up-right" class="size-4" />
            </a>
        </div>
    </div>
</template>
