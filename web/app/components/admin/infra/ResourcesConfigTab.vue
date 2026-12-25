<script setup lang="ts">
import type {
    CloudflareInfraSnapshot,
    InfraScope,
    RailwayInfraSnapshot,
} from "~~/shared/types/infra";
import {
    formatBytes,
    formatCompactNumber,
    formatDeploymentStatus,
    formatNumber,
    formatPercent,
} from "~~/shared/utils/format";

import {
    deploymentStatusDotClass,
    formatBuilderLabel,
    formatRestartPolicy,
} from "~/utils/infra-styles";

const props = defineProps<{
    core: RailwayInfraSnapshot | null;
    web: CloudflareInfraSnapshot | null;
    selectedScope: InfraScope;
    pending: boolean;
}>();

const envFilter = ref("");

const showCore = computed(() => props.selectedScope !== "web");
const showWeb = computed(() => props.selectedScope !== "core");

const filteredEnvKeys = computed(() => {
    const keys = props.core?.env_keys.keys ?? [];
    const q = envFilter.value.trim().toLowerCase();
    const list = q ? keys.filter((k) => k.toLowerCase().includes(q)) : keys;
    return list.map((key) => ({
        key,
        group: key.startsWith("RAILWAY_") ? "Platform" : "App",
    }));
});

const replicaSummary = computed(() => {
    const svc = props.core?.service;
    if (!svc) {
        return "-";
    }
    const running = svc.running_instances.filter(
        (i) => i.status.toUpperCase() === "RUNNING",
    ).length;
    const total = svc.running_instances.length;
    if (total > 0 && svc.configured_replicas !== null) {
        return `${running} running / ${svc.configured_replicas} configured`;
    }
    if (total > 0) {
        return `${running} / ${total} running`;
    }
    if (svc.configured_replicas !== null) {
        return `${svc.configured_replicas} configured`;
    }
    return "-";
});

const rolloutSummary = computed(() => {
    const svc = props.core?.service;
    if (!svc) {
        return "-";
    }
    const parts: string[] = [];
    if (svc.draining_seconds !== null) {
        parts.push(`${svc.draining_seconds}s drain`);
    }
    if (svc.overlap_seconds !== null) {
        parts.push(`${svc.overlap_seconds}s overlap`);
    }
    return parts.join(" · ") || "Default";
});

const healthcheckSummary = computed(() => {
    const svc = props.core?.service;
    if (!svc?.healthcheck_path) {
        return "None";
    }
    if (svc.healthcheck_timeout !== null) {
        return `${svc.healthcheck_path} (${svc.healthcheck_timeout}s)`;
    }
    return svc.healthcheck_path;
});
</script>

<template>
    <div v-if="pending" class="grid grid-cols-1 gap-8 lg:grid-cols-2" aria-hidden="true">
        <div class="space-y-3">
            <USkeleton class="h-5 w-40 rounded" />
            <USkeleton v-for="n in 6" :key="`c-${n}`" class="h-7 w-full rounded" />
        </div>
        <div class="space-y-3">
            <USkeleton class="h-5 w-40 rounded" />
            <USkeleton v-for="n in 6" :key="`w-${n}`" class="h-7 w-full rounded" />
        </div>
    </div>

    <div
        v-else
        class="grid flex-1 grid-cols-1"
        :class="
            showCore && showWeb
                ? 'divide-y divide-neutral-200/80 lg:grid-cols-2 lg:divide-x lg:divide-y-0 dark:divide-neutral-800/80'
                : ''
        "
    >
        <!-- Core · Railway -->
        <div v-if="showCore" class="flex flex-col" :class="showWeb ? 'pb-7 lg:pb-0 lg:pr-7' : ''">
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Core · Railway
                </h2>
                <span
                    v-if="core?.latest_deployment"
                    class="inline-flex items-center gap-1.5 text-[13px] font-medium text-neutral-700 dark:text-neutral-300"
                >
                    <span
                        class="h-1.5 w-1.5 rounded-full"
                        :class="deploymentStatusDotClass(core.latest_deployment.status)"
                    />
                    <span>{{ formatDeploymentStatus(core.latest_deployment.status) }}</span>
                </span>
            </div>

            <AdminEmptyState
                v-if="core && !core.configured"
                figure="plug"
                figure-label="Railway not configured"
                description="Set RAILWAY_API_TOKEN, RAILWAY_PROJECT_ID, RAILWAY_ENVIRONMENT_ID, and RAILWAY_SERVICE_ID to inspect Core service configuration."
                padding-class="py-8"
            />

            <template v-else-if="core">
                <dl v-if="core.service" class="space-y-2.5 text-[13px]/5">
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Source</dt>
                        <dd
                            class="font-id truncate text-neutral-950 dark:text-white"
                            :title="
                                core.service.source_repo ?? core.service.source_image ?? undefined
                            "
                        >
                            {{ core.service.source_repo ?? core.service.source_image ?? "-" }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Builder</dt>
                        <dd class="truncate text-neutral-950 dark:text-white">
                            {{
                                formatBuilderLabel(
                                    core.service.builder,
                                    core.service.dockerfile_path,
                                )
                            }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Region</dt>
                        <dd class="font-id truncate text-neutral-950 dark:text-white">
                            {{
                                core.service.configured_regions.length > 0
                                    ? core.service.configured_regions.join(", ")
                                    : (core.service.region ?? "-")
                            }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Replicas</dt>
                        <dd class="tabular-nums text-neutral-950 dark:text-white">
                            {{ replicaSummary }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Healthcheck</dt>
                        <dd class="font-id whitespace-nowrap text-neutral-950 dark:text-white">
                            {{ healthcheckSummary }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Session handoff</dt>
                        <dd class="tabular-nums text-neutral-950 dark:text-white">
                            {{ rolloutSummary }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Restart policy</dt>
                        <dd class="tabular-nums text-neutral-950 dark:text-white">
                            {{
                                formatRestartPolicy(
                                    core.service.restart_policy_type,
                                    core.service.restart_policy_max_retries,
                                )
                            }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">App sleep</dt>
                        <dd class="text-neutral-950 dark:text-white">
                            {{
                                core.service.sleep_application === null
                                    ? "Unknown"
                                    : core.service.sleep_application
                                      ? "Enabled"
                                      : "Disabled (Gateway resident)"
                            }}
                        </dd>
                    </div>
                    <div
                        v-if="core.service.domains.length > 0"
                        class="flex items-baseline justify-between gap-4"
                    >
                        <dt class="shrink-0 text-neutral-500 dark:text-neutral-400">Domains</dt>
                        <dd class="font-id truncate text-right text-neutral-950 dark:text-white">
                            {{ core.service.domains.map((d) => d.domain).join(", ") }}
                        </dd>
                    </div>
                </dl>

                <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                    {{ core.error ?? "Service configuration unavailable." }}
                </p>

                <!-- Persistent volume -->
                <div class="mt-5 border-t border-neutral-100 pt-5 dark:border-neutral-900">
                    <div class="flex items-baseline justify-between gap-2">
                        <h3 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                            Volume{{
                                core.volume?.mount_path ? ` (${core.volume.mount_path})` : ""
                            }}
                        </h3>
                        <span
                            v-if="core.volume"
                            class="whitespace-nowrap text-[13px]/5 font-medium tabular-nums"
                            :class="
                                core.volume.usage_ratio > 0.85
                                    ? 'text-amber-700 dark:text-amber-400'
                                    : 'text-neutral-500 dark:text-neutral-400'
                            "
                        >
                            {{ formatPercent(core.volume.usage_ratio) }}
                        </span>
                    </div>

                    <template v-if="core.volume">
                        <p
                            class="mt-3.5 text-[22px]/7 font-semibold tracking-tight tabular-nums text-neutral-950 dark:text-white"
                        >
                            <span class="text-trim">{{
                                formatNumber(core.volume.current_size_mb)
                            }}</span>
                            <span
                                class="ms-1 text-[13px]/5 font-normal text-neutral-500 dark:text-neutral-400"
                            >
                                / {{ formatNumber(core.volume.size_mb) }} MB
                            </span>
                        </p>
                        <UProgress
                            :model-value="
                                Math.min(100, Math.round(core.volume.usage_ratio * 1000) / 10)
                            "
                            :max="100"
                            :color="core.volume.usage_ratio > 0.85 ? 'warning' : 'neutral'"
                            size="sm"
                            class="mt-3.5"
                            :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                        />
                        <p
                            v-if="core.volume.name || core.volume.region || core.volume.state"
                            class="mt-2.5 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                        >
                            {{
                                [core.volume.name, core.volume.region, core.volume.state]
                                    .filter(Boolean)
                                    .join(" · ")
                            }}
                        </p>
                    </template>
                    <p v-else class="mt-2 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                        {{ core.volume_error ?? "Volume not configured." }}
                    </p>
                </div>

                <!-- Environment variable keys only -->
                <div class="mt-5 border-t border-neutral-100 pt-5 dark:border-neutral-900">
                    <div class="mb-3 flex flex-wrap items-baseline justify-between gap-2">
                        <h3 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                            Environment variables
                        </h3>
                        <span
                            class="text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{
                                core.env_keys.available
                                    ? `${formatNumber(core.env_keys.total_count)} keys · values hidden`
                                    : "Unavailable"
                            }}
                        </span>
                    </div>

                    <template v-if="core.env_keys.available">
                        <div v-if="core.env_keys.total_count > 8" class="mb-3">
                            <UInput
                                v-model="envFilter"
                                size="sm"
                                color="neutral"
                                variant="outline"
                                icon="i-ph-magnifying-glass"
                                placeholder="Filter variable keys..."
                                aria-label="Filter environment variable keys"
                                class="w-full max-w-xs"
                            />
                        </div>

                        <div
                            v-if="filteredEnvKeys.length > 0"
                            tabindex="0"
                            role="region"
                            aria-label="Environment variable keys"
                            class="max-h-60 overflow-y-auto border-t border-neutral-100 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-neutral-950 dark:border-neutral-900 dark:focus-visible:outline-white"
                        >
                            <ul class="divide-y divide-neutral-100 dark:divide-neutral-900">
                                <li
                                    v-for="item in filteredEnvKeys"
                                    :key="item.key"
                                    class="flex items-center justify-between gap-3 py-2 last:pb-0 text-[13px]/5"
                                >
                                    <span
                                        class="font-id truncate text-neutral-900 dark:text-neutral-100"
                                    >
                                        {{ item.key }}
                                    </span>
                                    <span
                                        class="shrink-0 whitespace-nowrap text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                                    >
                                        {{ item.group }}
                                    </span>
                                </li>
                            </ul>
                        </div>
                        <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                            No variable keys match that filter.
                        </p>
                    </template>
                    <p v-else class="text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                        {{ core.env_keys.error ?? "Environment variable keys unavailable." }}
                    </p>
                </div>
            </template>

            <p v-else class="text-[13px] text-neutral-500 dark:text-neutral-400">
                Core infrastructure details are currently unavailable.
            </p>
        </div>

        <!-- Web · Cloudflare -->
        <div v-if="showWeb" class="flex flex-col" :class="showCore ? 'pt-7 lg:pl-7 lg:pt-0' : ''">
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    Web · Cloudflare
                </h2>
                <span
                    v-if="web"
                    class="inline-flex items-center gap-1.5 text-[13px] font-medium text-neutral-700 dark:text-neutral-300"
                >
                    <span
                        class="h-1.5 w-1.5 rounded-full"
                        :class="
                            web.configured ? 'bg-emerald-500' : 'bg-neutral-300 dark:bg-neutral-700'
                        "
                    />
                    <span>{{ web.configured ? "Connected" : "Edge local" }}</span>
                </span>
            </div>

            <template v-if="web">
                <dl class="space-y-2.5 text-[13px]/5">
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Worker script</dt>
                        <dd class="font-id whitespace-nowrap text-neutral-950 dark:text-white">
                            {{ web.script_name }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Plan</dt>
                        <dd class="text-neutral-950 dark:text-white">
                            {{ web.plan === "paid" ? "Workers Paid" : "Workers Free" }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Placement</dt>
                        <dd class="text-neutral-950 dark:text-white">
                            {{
                                web.placement_mode === "smart"
                                    ? "Smart Placement"
                                    : (web.placement_mode ?? "Smart Placement")
                            }}
                        </dd>
                    </div>
                    <div
                        v-if="web.compatibility_date"
                        class="flex items-baseline justify-between gap-4"
                    >
                        <dt class="text-neutral-500 dark:text-neutral-400">Compatibility</dt>
                        <dd class="font-id whitespace-nowrap text-neutral-950 dark:text-white">
                            {{ web.compatibility_date }}
                        </dd>
                    </div>
                    <div class="flex items-baseline justify-between gap-4">
                        <dt class="text-neutral-500 dark:text-neutral-400">Cron schedule</dt>
                        <dd class="font-id whitespace-nowrap text-neutral-950 dark:text-white">
                            {{
                                web.cron_schedules.length > 0
                                    ? web.cron_schedules.join(", ")
                                    : "* * * * *"
                            }}
                        </dd>
                    </div>
                    <div
                        v-if="web.worker_summary"
                        class="flex items-baseline justify-between gap-4"
                    >
                        <dt class="text-neutral-500 dark:text-neutral-400">CPU latency (month)</dt>
                        <dd class="whitespace-nowrap tabular-nums text-neutral-950 dark:text-white">
                            p50 {{ web.worker_summary.cpu_p50_ms.toFixed(1) }} ms · p99
                            {{ web.worker_summary.cpu_p99_ms.toFixed(1) }} ms
                        </dd>
                    </div>
                    <div
                        v-if="web.worker_summary"
                        class="flex items-baseline justify-between gap-4"
                    >
                        <dt class="text-neutral-500 dark:text-neutral-400">Requests (month)</dt>
                        <dd class="whitespace-nowrap tabular-nums text-neutral-950 dark:text-white">
                            {{ formatCompactNumber(web.worker_summary.requests) }}
                            <span
                                v-if="web.worker_summary.errors > 0"
                                class="text-rose-700 dark:text-rose-400"
                            >
                                · {{ formatNumber(web.worker_summary.errors) }} err
                            </span>
                        </dd>
                    </div>
                </dl>

                <p
                    v-if="web.settings_error"
                    class="mt-3 text-[13px]/5 text-neutral-500 dark:text-neutral-400"
                >
                    {{ web.settings_error }}
                </p>

                <!-- D1 Database -->
                <div class="mt-5 border-t border-neutral-100 pt-5 dark:border-neutral-900">
                    <div class="flex items-baseline justify-between gap-2">
                        <h3 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                            Database (D1)
                        </h3>
                        <span
                            v-if="web.d1"
                            class="whitespace-nowrap text-[13px]/5 font-medium tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ formatPercent(web.d1.usage_ratio, 2) }}
                        </span>
                    </div>

                    <template v-if="web.d1">
                        <p
                            class="mt-3.5 text-[22px]/7 font-semibold tracking-tight tabular-nums text-neutral-950 dark:text-white"
                        >
                            <span class="text-trim">{{
                                formatBytes(web.d1.database_size_bytes)
                            }}</span>
                            <span
                                class="ms-1 text-[13px]/5 font-normal text-neutral-500 dark:text-neutral-400"
                            >
                                / {{ formatBytes(web.d1.storage_limit_bytes) }}
                            </span>
                        </p>
                        <UProgress
                            :model-value="Math.min(100, Math.round(web.d1.usage_ratio * 1000) / 10)"
                            :max="100"
                            color="neutral"
                            size="sm"
                            class="mt-3.5"
                            :ui="{ base: 'h-1.5 bg-neutral-100 dark:bg-neutral-900' }"
                        />
                        <p
                            class="mt-2.5 text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ formatCompactNumber(web.d1.read_queries) }} reads ·
                            {{ formatCompactNumber(web.d1.write_queries) }} writes
                        </p>
                    </template>
                    <p v-else class="mt-2 text-[13px]/5 text-neutral-500 dark:text-neutral-400">
                        {{
                            web.configured
                                ? "D1 storage metrics unavailable."
                                : "Configure CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID for D1 metrics."
                        }}
                    </p>
                </div>

                <!-- Bindings (when Workers Scripts Read is enabled) -->
                <div
                    v-if="web.bindings.length > 0"
                    class="mt-5 border-t border-neutral-100 pt-5 dark:border-neutral-900"
                >
                    <div class="mb-2 flex items-baseline justify-between gap-2">
                        <h3 class="text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                            Worker bindings
                        </h3>
                        <span
                            class="whitespace-nowrap text-[13px]/5 tabular-nums text-neutral-500 dark:text-neutral-400"
                        >
                            {{ formatNumber(web.bindings.length) }} bindings
                        </span>
                    </div>
                    <ul class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <li
                            v-for="binding in web.bindings"
                            :key="binding.name"
                            class="flex items-center justify-between gap-3 py-2 last:pb-0 text-[13px]/5"
                        >
                            <span class="font-id truncate text-neutral-900 dark:text-neutral-100">
                                {{ binding.name }}
                            </span>
                            <span class="shrink-0 truncate text-neutral-500 dark:text-neutral-400">
                                {{
                                    binding.detail
                                        ? `${binding.type} · ${binding.detail}`
                                        : binding.type
                                }}
                            </span>
                        </li>
                    </ul>
                </div>

                <!-- Integrations -->
                <div class="mt-5 border-t border-neutral-100 pt-5 dark:border-neutral-900">
                    <h3 class="mb-2 text-[14px]/5 font-semibold text-neutral-950 dark:text-white">
                        Integrations
                    </h3>
                    <ul class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <li
                            v-for="item in web.integrations"
                            :key="item.id"
                            class="flex items-center justify-between gap-3 py-2 last:pb-0 text-[13px]/5"
                        >
                            <span class="text-neutral-700 dark:text-neutral-300">
                                {{ item.label }}
                            </span>
                            <span
                                class="inline-flex items-center gap-1.5 whitespace-nowrap text-neutral-500 dark:text-neutral-400"
                            >
                                <span
                                    class="size-1.5 rounded-full"
                                    :class="
                                        item.configured
                                            ? 'bg-emerald-500'
                                            : 'bg-neutral-300 dark:bg-neutral-700'
                                    "
                                />
                                <span>{{
                                    item.detail ?? (item.configured ? "Set" : "Unset")
                                }}</span>
                            </span>
                        </li>
                    </ul>
                </div>
            </template>

            <p v-else class="text-[13px] text-neutral-500 dark:text-neutral-400">
                Web infrastructure details are currently unavailable.
            </p>
        </div>
    </div>
</template>
