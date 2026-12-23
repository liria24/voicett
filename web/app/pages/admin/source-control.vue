<script setup lang="ts">
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";
import type {
    PackageDependencyItem,
    PackageEcosystem,
    PackageUpdateKind,
    SecurityScannerStatus,
    SecuritySeverity,
    SourceControlCheckState,
    SourceControlPackagesSnapshot,
    SourceControlSnapshot,
    SourceControlThreadItem,
    SourceControlThreadState,
} from "~~/shared/types/source-control";
import {
    formatDurationSeconds,
    formatNumber,
    formatPackageUpdateKind,
    formatRelativeTime,
    formatSecuritySeverity,
    formatSecuritySource,
} from "~~/shared/utils/format";
import { mergeAndDeduplicateSecurityAlerts } from "~~/shared/utils/security-alerts";

definePageMeta({
    layout: "admin",
    auth: "user",
});

useHead({
    title: "Source Control - voicett",
});

type ThreadTab = "pull_requests" | "issues";
type SecurityFilter = "all" | "high_plus" | "medium_low";
type PackageViewFilter = "outdated" | "all" | "dep_prs";
type EcosystemFilter = "all" | PackageEcosystem;

const SNAPSHOT_CACHE_TTL_MS = 120_000;
const PACKAGES_CACHE_TTL_MS = 10 * 60_000;

const selectedThreadTab = ref<ThreadTab>("pull_requests");
const selectedThreadState = ref<SourceControlThreadState>("open");
const selectedSecurityFilter = ref<SecurityFilter>("all");
const selectedPackageView = ref<PackageViewFilter>("outdated");
const selectedEcosystem = ref<EcosystemFilter>("all");

const errorMessage = ref<string | null>(null);

const threadTabOptions: readonly SegmentedOption<ThreadTab>[] = [
    { value: "pull_requests", label: "PRs" },
    { value: "issues", label: "Issues" },
];

const threadStateOptions: readonly SegmentedOption<SourceControlThreadState>[] = [
    { value: "open", label: "Open" },
    { value: "closed", label: "Closed" },
];

const securityFilterOptions: readonly SegmentedOption<SecurityFilter>[] = [
    { value: "all", label: "All" },
    { value: "high_plus", label: "Critical / High" },
    { value: "medium_low", label: "Medium / Low" },
];

const packageViewOptions: readonly SegmentedOption<PackageViewFilter>[] = [
    { value: "outdated", label: "Outdated" },
    { value: "all", label: "All" },
    { value: "dep_prs", label: "Dep PRs" },
];

const ecosystemOptions: readonly SegmentedOption<EcosystemFilter>[] = [
    { value: "all", label: "All" },
    { value: "go", label: "Go" },
    { value: "npm", label: "npm" },
];

const snapshotsByState = ref<Partial<Record<SourceControlThreadState, SourceControlSnapshot>>>({
    open: adminClientCache.getSourceControl("open") ?? undefined,
    closed: adminClientCache.getSourceControl("closed") ?? undefined,
});

const packagesSnapshot = ref<SourceControlPackagesSnapshot | null>(
    adminClientCache.getSourceControlPackages(),
);

const snapshotTask = useAbortableTask();
const packagesTask = useAbortableTask();

function handleAuthFailure(res: Response): boolean {
    if (res.status === 401 || res.status === 403) {
        window.location.href = "/login";
        return true;
    }
    return false;
}

function storeSnapshot(snap: SourceControlSnapshot): void {
    adminClientCache.setSourceControl(snap.state, snap);
    snapshotsByState.value = {
        ...snapshotsByState.value,
        [snap.state]: snap,
    };
}

async function loadSnapshot(state: SourceControlThreadState, force = false): Promise<void> {
    selectedThreadState.value = state;
    const cached = snapshotsByState.value[state] ?? adminClientCache.getSourceControl(state);
    if (!force && cached && adminClientCache.isSourceControlFresh(state, SNAPSHOT_CACHE_TTL_MS)) {
        snapshotsByState.value = { ...snapshotsByState.value, [state]: cached };
        snapshotTask.abort();
        return;
    }

    await snapshotTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch(
                `/api/admin/source-control?state=${state}${force ? "&refresh=1" : ""}`,
                { signal },
            );
            if (handleAuthFailure(res) || !isCurrent()) {
                return;
            }
            if (!res.ok) {
                errorMessage.value = "Failed to load source control data.";
                return;
            }
            const data = (await res.json()) as SourceControlSnapshot;
            if (isCurrent()) {
                storeSnapshot(data);
            }
        } catch {
            if (isCurrent()) {
                errorMessage.value = "Failed to load source control data.";
            }
        }
    });
}

async function loadPackages(force = false): Promise<void> {
    const cached = packagesSnapshot.value ?? adminClientCache.getSourceControlPackages();
    if (!force && cached && adminClientCache.isSourceControlPackagesFresh(PACKAGES_CACHE_TTL_MS)) {
        packagesSnapshot.value = cached;
        packagesTask.abort();
        return;
    }

    await packagesTask.run(async ({ signal, isCurrent }) => {
        try {
            const res = await fetch(
                `/api/admin/source-control/packages${force ? "?refresh=1" : ""}`,
                { signal },
            );
            if (handleAuthFailure(res) || !isCurrent()) {
                return;
            }
            if (!res.ok) {
                return;
            }
            const data = (await res.json()) as SourceControlPackagesSnapshot;
            if (isCurrent()) {
                packagesSnapshot.value = data;
                adminClientCache.setSourceControlPackages(data);
            }
        } catch {
            // Non-fatal: primary source control panel stays usable.
        }
    });
}

async function refreshAll(force = true): Promise<void> {
    errorMessage.value = null;
    if (force) {
        const sibling: SourceControlThreadState =
            selectedThreadState.value === "open" ? "closed" : "open";
        adminClientCache.clearSourceControl(sibling);
    }
    await Promise.all([loadSnapshot(selectedThreadState.value, force), loadPackages(force)]);
}

if (import.meta.client) {
    void Promise.all([loadSnapshot(selectedThreadState.value, false), loadPackages(false)]);
}

const activeSnapshot = computed<SourceControlSnapshot | null>(
    () => snapshotsByState.value[selectedThreadState.value] ?? null,
);

const openSnapshot = computed<SourceControlSnapshot | null>(
    () => snapshotsByState.value.open ?? activeSnapshot.value,
);

const isLoading = computed(() => snapshotTask.loading.value || packagesTask.loading.value);
const snapshotPending = computed(
    () => snapshotTask.loading.value && activeSnapshot.value === null,
);
const packagesPending = computed(
    () => packagesTask.loading.value && packagesSnapshot.value === null,
);

const visibleThreads = computed<SourceControlThreadItem[]>(() => {
    const snap = activeSnapshot.value;
    if (!snap) {
        return [];
    }
    return selectedThreadTab.value === "pull_requests" ? snap.pull_requests : snap.issues;
});

const openDependencyPrs = computed<SourceControlThreadItem[]>(
    () => openSnapshot.value?.dependency_prs ?? [],
);

const mergedSecurityAlerts = computed(() =>
    mergeAndDeduplicateSecurityAlerts(
        openSnapshot.value?.security_alerts ?? [],
        packagesSnapshot.value?.osv_alerts ?? [],
    ),
);

const filteredSecurityAlerts = computed(() => {
    const list = mergedSecurityAlerts.value;
    if (selectedSecurityFilter.value === "high_plus") {
        return list.filter((a) => a.severity === "critical" || a.severity === "high");
    }
    if (selectedSecurityFilter.value === "medium_low") {
        return list.filter(
            (a) => a.severity === "medium" || a.severity === "low" || a.severity === "unknown",
        );
    }
    return list;
});

const allScannerStatuses = computed<SecurityScannerStatus[]>(() => {
    const base = [...(openSnapshot.value?.security_sources ?? [])];
    if (packagesSnapshot.value?.osv_status) {
        base.push(packagesSnapshot.value.osv_status);
    }
    return base;
});

const securityCounts = computed(() => {
    let critical = 0;
    let high = 0;
    let medium = 0;
    let low = 0;
    for (const alert of mergedSecurityAlerts.value) {
        if (alert.severity === "critical") {
            critical++;
        } else if (alert.severity === "high") {
            high++;
        } else if (alert.severity === "medium") {
            medium++;
        } else if (alert.severity === "low") {
            low++;
        }
    }
    return {
        total: mergedSecurityAlerts.value.length,
        critical,
        high,
        medium,
        low,
    };
});

const securityDot = computed<"online" | "warn" | "error" | undefined>(() => {
    if (!openSnapshot.value?.configured) {
        return undefined;
    }
    if (securityCounts.value.critical > 0 || securityCounts.value.high > 0) {
        return "error";
    }
    if (securityCounts.value.total > 0) {
        return "warn";
    }
    return "online";
});

const securityDetail = computed(() => {
    if (!openSnapshot.value) {
        return "Loading...";
    }
    if (!openSnapshot.value.configured) {
        return "Not configured";
    }
    const c = securityCounts.value;
    if (c.total === 0) {
        return "No open advisories";
    }
    const parts: string[] = [];
    if (c.critical > 0) {
        parts.push(`${c.critical} critical`);
    }
    if (c.high > 0) {
        parts.push(`${c.high} high`);
    }
    if (c.medium > 0) {
        parts.push(`${c.medium} medium`);
    }
    if (c.low > 0) {
        parts.push(`${c.low} low`);
    }
    return parts.join(" · ");
});

const prKpiMeta = computed(() => {
    const prs = openSnapshot.value?.pull_requests ?? [];
    if (!openSnapshot.value?.configured) {
        return undefined;
    }
    const failing = prs.filter((p) => p.checks?.state === "failure").length;
    if (failing > 0) {
        return `${failing} failing`;
    }
    const drafts = prs.filter((p) => p.is_draft).length;
    return drafts > 0 ? `${drafts} draft` : undefined;
});

const prKpiDetail = computed(() => {
    if (!openSnapshot.value) {
        return "Loading...";
    }
    if (!openSnapshot.value.configured) {
        return "Not configured";
    }
    const depCount = openSnapshot.value.dependency_prs.length;
    return depCount > 0 ? `${depCount} dependency PRs` : "No dependency PRs";
});

const issueKpiDetail = computed(() => {
    const snap = openSnapshot.value;
    if (!snap) {
        return "Loading...";
    }
    if (!snap.configured) {
        return "Not configured";
    }
    if (snap.rate_limit) {
        return `${snap.repo.full_name} · ${formatNumber(snap.rate_limit.remaining)} API left`;
    }
    return snap.repo.full_name;
});

const packageKpiDetail = computed(() => {
    const pkg = packagesSnapshot.value;
    if (!pkg) {
        return packagesPending.value ? "Scanning manifests..." : "Unavailable";
    }
    if (!pkg.configured) {
        return "Not configured";
    }
    const s = pkg.summary;
    if (s.outdated === 0) {
        return `${formatNumber(s.total_direct)} direct deps up to date`;
    }
    const parts: string[] = [];
    if (s.major > 0) {
        parts.push(`${s.major} major`);
    }
    if (s.minor > 0) {
        parts.push(`${s.minor} minor`);
    }
    if (s.patch > 0) {
        parts.push(`${s.patch} patch`);
    }
    return parts.join(" · ");
});

const filteredDependencies = computed<PackageDependencyItem[]>(() => {
    const list = packagesSnapshot.value?.dependencies ?? [];
    return list.filter((dep) => {
        if (selectedEcosystem.value !== "all" && dep.ecosystem !== selectedEcosystem.value) {
            return false;
        }
        if (selectedPackageView.value === "outdated") {
            return (
                dep.update_kind === "major" ||
                dep.update_kind === "minor" ||
                dep.update_kind === "patch"
            );
        }
        return true;
    });
});

function checkDotClass(state: SourceControlCheckState | undefined): string {
    switch (state) {
        case "success":
            return "bg-emerald-500";
        case "failure":
            return "bg-rose-500";
        case "pending":
            return "bg-amber-500";
        default:
            return "bg-neutral-300 dark:bg-neutral-700";
    }
}

function checkStateLabel(state: SourceControlCheckState | undefined): string {
    switch (state) {
        case "success":
            return "Passed";
        case "failure":
            return "Failed";
        case "pending":
            return "Running";
        case "neutral":
            return "Neutral";
        default:
            return "Unknown";
    }
}

function severityPillClass(severity: SecuritySeverity): string {
    switch (severity) {
        case "critical":
            return "bg-rose-100 text-rose-800 dark:bg-rose-950/70 dark:text-rose-300";
        case "high":
            return "bg-rose-50 text-rose-700 dark:bg-rose-950/50 dark:text-rose-300";
        case "medium":
            return "bg-amber-50 text-amber-800 dark:bg-amber-950/50 dark:text-amber-300";
        case "low":
            return "bg-neutral-100 text-neutral-700 dark:bg-neutral-900 dark:text-neutral-300";
        default:
            return "bg-neutral-100 text-neutral-500 dark:bg-neutral-900 dark:text-neutral-400";
    }
}

function updatePillClass(kind: PackageUpdateKind): string {
    switch (kind) {
        case "major":
            return "bg-rose-50 text-rose-700 dark:bg-rose-950/50 dark:text-rose-300";
        case "minor":
            return "bg-amber-50 text-amber-800 dark:bg-amber-950/50 dark:text-amber-300";
        case "patch":
            return "bg-emerald-50 text-emerald-700 dark:bg-emerald-950/50 dark:text-emerald-300";
        case "prerelease":
            return "bg-neutral-100 text-neutral-600 dark:bg-neutral-900 dark:text-neutral-300";
        default:
            return "text-neutral-500 dark:text-neutral-400";
    }
}

function scannerDotClass(status: SecurityScannerStatus["status"]): string {
    switch (status) {
        case "ok":
            return "bg-emerald-500";
        case "error":
            return "bg-rose-500";
        default:
            return "bg-neutral-300 dark:bg-neutral-700";
    }
}

function safeHexColor(raw: string | undefined): string | undefined {
    if (!raw) {
        return undefined;
    }
    const cleaned = raw.replace(/^#/, "");
    return /^[0-9a-fA-F]{6}$/.test(cleaned) ? `#${cleaned}` : undefined;
}
</script>

<template>
    <AdminPanel
        id="source-control"
        title="Source Control"
        :loading="isLoading"
        @refresh="refreshAll(true)"
    >
        <template #controls>
            <UButton
                v-if="openSnapshot?.repo.url"
                :to="openSnapshot.repo.url"
                target="_blank"
                external
                color="neutral"
                variant="outline"
                size="sm"
                icon="i-ph-github-logo"
                trailing-icon="i-ph-arrow-up-right"
                :label="openSnapshot.repo.full_name"
                class="hidden bg-white sm:inline-flex dark:bg-neutral-950"
            />
        </template>

        <UAlert
            v-if="errorMessage"
            color="error"
            variant="subtle"
            :description="errorMessage"
            class="mb-6"
        />

        <UAlert
            v-else-if="activeSnapshot && !activeSnapshot.configured"
            color="neutral"
            variant="outline"
            title="Source Control not configured."
            description="Configure an organization GitHub App via FORGES_GITHUB_APP_ID, FORGES_GITHUB_PRIVATE_KEY, and FORGES_GITHUB_INSTALLATION_ID to enable Source Control."
            class="mb-6 bg-white dark:bg-neutral-950"
        />

        <UAlert
            v-else-if="activeSnapshot?.error"
            color="warning"
            variant="subtle"
            title="Partial Source Control data."
            :description="activeSnapshot.error"
            class="mb-6"
        />

        <StatGrid :cols="4">
            <StatCard
                label="Open PRs"
                :value="
                    openSnapshot?.configured
                        ? formatNumber(openSnapshot.pull_requests.length)
                        : '-'
                "
                :meta="prKpiMeta"
                :detail="prKpiDetail"
            />
            <StatCard
                label="Open Issues"
                :value="openSnapshot?.configured ? formatNumber(openSnapshot.issues.length) : '-'"
                :meta="openSnapshot?.repo.default_branch"
                :detail="issueKpiDetail"
            />
            <StatCard
                label="Security Alerts"
                :value="openSnapshot?.configured ? formatNumber(securityCounts.total) : '-'"
                :status-dot="securityDot"
                meta="GitHub + OSV"
                :detail="securityDetail"
            />
            <StatCard
                label="Package Updates"
                :value="
                    packagesSnapshot?.available
                        ? formatNumber(packagesSnapshot.summary.outdated)
                        : '-'
                "
                meta="Go + npm"
                :detail="packageKpiDetail"
            />
        </StatGrid>

        <!-- Pull Requests & Issues -->
        <section
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
                <div class="flex items-baseline gap-2">
                    <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                        {{
                            selectedThreadTab === "pull_requests" ? "Pull requests" : "Issues"
                        }}
                    </h2>
                    <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                        {{ activeSnapshot?.configured ? formatNumber(visibleThreads.length) : "-" }}
                    </span>
                </div>

                <div class="flex flex-wrap items-center gap-2">
                    <SegmentedControl
                        v-model="selectedThreadTab"
                        :options="threadTabOptions"
                        label="Thread kind"
                    />
                    <SegmentedControl
                        :model-value="selectedThreadState"
                        :options="threadStateOptions"
                        label="Thread state"
                        @update:model-value="loadSnapshot($event)"
                    />
                </div>
            </div>

            <div v-if="snapshotPending" class="space-y-2.5" aria-hidden="true">
                <USkeleton class="h-14 w-full rounded-lg" />
                <USkeleton class="h-14 w-full rounded-lg" />
                <USkeleton class="h-14 w-full rounded-lg" />
            </div>

            <UEmpty
                v-else-if="!activeSnapshot?.configured || visibleThreads.length === 0"
                variant="naked"
                :description="
                    !activeSnapshot?.configured
                        ? 'Connect a GitHub App to inspect pull requests and issues.'
                        : selectedThreadTab === 'pull_requests'
                          ? `No ${selectedThreadState} pull requests.`
                          : `No ${selectedThreadState} issues.`
                "
                :ui="{
                    root: 'py-8',
                    description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                }"
            />

            <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <li
                    v-for="thread in visibleThreads"
                    :key="`${thread.kind}-${thread.number}`"
                    class="flex flex-col justify-between gap-2 py-3.5 first:pt-1 last:pb-1 sm:flex-row sm:items-center sm:gap-4"
                >
                    <div class="min-w-0 flex-1">
                        <div class="flex flex-wrap items-center gap-2">
                            <UIcon
                                :name="
                                    thread.kind === 'pull_request'
                                        ? thread.state === 'merged'
                                            ? 'i-ph-git-merge'
                                            : 'i-ph-git-pull-request'
                                        : 'i-ph-record'
                                "
                                class="size-4 shrink-0"
                                :class="
                                    thread.state === 'merged'
                                        ? 'text-violet-500'
                                        : thread.is_draft
                                          ? 'text-neutral-400'
                                          : thread.state === 'open'
                                            ? 'text-emerald-500'
                                            : 'text-neutral-400'
                                "
                            />
                            <a
                                v-if="thread.url"
                                :href="thread.url"
                                target="_blank"
                                rel="noopener noreferrer"
                                class="truncate text-[14px] font-medium text-neutral-950 transition-colors hover:underline dark:text-white"
                            >
                                {{ thread.title }}
                            </a>
                            <span
                                v-else
                                class="truncate text-[14px] font-medium text-neutral-950 dark:text-white"
                            >
                                {{ thread.title }}
                            </span>
                            <span
                                v-if="thread.is_draft"
                                class="rounded-md bg-neutral-100 px-1.5 py-0.5 text-[11px] font-medium text-neutral-600 dark:bg-neutral-900 dark:text-neutral-400"
                            >
                                Draft
                            </span>
                            <span
                                v-if="thread.is_dependency_pr"
                                class="rounded-md bg-amber-50 px-1.5 py-0.5 text-[11px] font-medium text-amber-800 dark:bg-amber-950/50 dark:text-amber-300"
                            >
                                Deps
                            </span>
                            <span
                                v-for="label in thread.labels.slice(0, 4)"
                                :key="label.name"
                                class="inline-flex items-center gap-1 rounded-md border border-neutral-200 px-1.5 py-0.5 text-[11px] text-neutral-700 dark:border-neutral-800 dark:text-neutral-300"
                            >
                                <span
                                    v-if="safeHexColor(label.color)"
                                    class="h-1.5 w-1.5 rounded-full"
                                    :style="{ backgroundColor: safeHexColor(label.color) }"
                                />
                                {{ label.name }}
                            </span>
                        </div>

                        <div
                            class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 pl-6 text-[12px] text-neutral-500 tabular-nums dark:text-neutral-400"
                        >
                            <span>#{{ thread.number }}</span>
                            <template v-if="thread.author">
                                <span aria-hidden="true">·</span>
                                <span>{{ thread.author.login }}</span>
                            </template>
                            <template v-if="thread.head_branch && thread.base_branch">
                                <span aria-hidden="true">·</span>
                                <span class="truncate font-mono text-[11px]">
                                    {{ thread.head_branch }} → {{ thread.base_branch }}
                                </span>
                            </template>
                            <template v-if="typeof thread.comment_count === 'number' && thread.comment_count > 0">
                                <span aria-hidden="true">·</span>
                                <span>{{ thread.comment_count }} comments</span>
                            </template>
                            <span aria-hidden="true">·</span>
                            <span>{{ formatRelativeTime(thread.updated_at ?? thread.created_at) }}</span>
                        </div>
                    </div>

                    <div
                        v-if="thread.checks"
                        class="flex shrink-0 items-center gap-1.5 pl-6 text-[12px] text-neutral-600 sm:pl-0 dark:text-neutral-300"
                    >
                        <span
                            class="h-1.5 w-1.5 rounded-full"
                            :class="checkDotClass(thread.checks.state)"
                        />
                        <span>{{ checkStateLabel(thread.checks.state) }}</span>
                        <span
                            v-if="typeof thread.checks.total === 'number' && thread.checks.total > 0"
                            class="tabular-nums text-neutral-400 dark:text-neutral-500"
                        >
                            ({{ thread.checks.total }})
                        </span>
                    </div>
                </li>
            </ul>
        </section>

        <!-- Security Alerts -->
        <section
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
                <div class="flex items-baseline gap-2">
                    <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                        Security alerts
                    </h2>
                    <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                        {{ formatNumber(filteredSecurityAlerts.length) }}
                    </span>
                </div>

                <SegmentedControl
                    v-model="selectedSecurityFilter"
                    :options="securityFilterOptions"
                    label="Filter security severity"
                />
            </div>

            <div
                v-if="allScannerStatuses.length > 0"
                class="mb-4 flex flex-wrap items-center gap-2"
            >
                <UTooltip
                    v-for="scanner in allScannerStatuses"
                    :key="scanner.source"
                    :text="
                        scanner.detail ??
                        `${formatSecuritySource(scanner.source)}: ${scanner.count} open`
                    "
                >
                    <span
                        class="inline-flex items-center gap-1.5 rounded-md border border-neutral-200 bg-neutral-50 px-2 py-0.5 text-[12px] text-neutral-700 dark:border-neutral-800 dark:bg-neutral-900 dark:text-neutral-300"
                    >
                        <span
                            class="h-1.5 w-1.5 rounded-full"
                            :class="scannerDotClass(scanner.status)"
                        />
                        <span>{{ formatSecuritySource(scanner.source) }}</span>
                        <span
                            v-if="scanner.status === 'ok'"
                            class="tabular-nums text-neutral-400 dark:text-neutral-500"
                        >
                            {{ scanner.count }}
                        </span>
                    </span>
                </UTooltip>
            </div>

            <div v-if="snapshotPending && packagesPending" class="space-y-2.5" aria-hidden="true">
                <USkeleton class="h-14 w-full rounded-lg" />
                <USkeleton class="h-14 w-full rounded-lg" />
            </div>

            <UEmpty
                v-else-if="filteredSecurityAlerts.length === 0"
                variant="naked"
                :description="
                    !openSnapshot?.configured
                        ? 'Connect a GitHub App to inspect security alerts.'
                        : 'No matching security alerts.'
                "
                :ui="{
                    root: 'py-8',
                    description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                }"
            />

            <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                <li
                    v-for="alert in filteredSecurityAlerts"
                    :key="alert.id"
                    class="flex flex-col justify-between gap-2 py-3.5 first:pt-1 last:pb-1 sm:flex-row sm:items-start sm:gap-4"
                >
                    <div class="min-w-0 flex-1">
                        <div class="flex flex-wrap items-center gap-2">
                            <span
                                class="rounded-md px-1.5 py-0.5 text-[11px] font-semibold uppercase tracking-wide"
                                :class="severityPillClass(alert.severity)"
                            >
                                {{ formatSecuritySeverity(alert.severity) }}
                            </span>
                            <a
                                v-if="alert.url"
                                :href="alert.url"
                                target="_blank"
                                rel="noopener noreferrer"
                                class="text-[14px] font-medium text-neutral-950 transition-colors hover:underline dark:text-white"
                            >
                                {{ alert.title }}
                            </a>
                            <span
                                v-else
                                class="text-[14px] font-medium text-neutral-950 dark:text-white"
                            >
                                {{ alert.title }}
                            </span>
                        </div>

                        <div
                            class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[12px] text-neutral-500 tabular-nums dark:text-neutral-400"
                        >
                            <span>{{ formatSecuritySource(alert.source) }}</span>
                            <template v-if="alert.package_name">
                                <span aria-hidden="true">·</span>
                                <span class="font-mono text-neutral-700 dark:text-neutral-300">
                                    {{ alert.package_name }}
                                </span>
                            </template>
                            <template v-if="alert.ecosystem">
                                <span class="uppercase">{{ alert.ecosystem }}</span>
                            </template>
                            <template v-if="alert.installed_version">
                                <span aria-hidden="true">·</span>
                                <span>{{ alert.installed_version }}</span>
                            </template>
                            <template v-if="alert.fixed_version">
                                <span aria-hidden="true">→</span>
                                <span class="font-medium text-emerald-700 dark:text-emerald-400">
                                    fix {{ alert.fixed_version }}
                                </span>
                            </template>
                            <template v-if="alert.advisory_ids.length > 0">
                                <span aria-hidden="true">·</span>
                                <span class="font-mono text-[11px]">
                                    {{ alert.advisory_ids.slice(0, 2).join(", ") }}
                                </span>
                            </template>
                        </div>
                    </div>

                    <span
                        v-if="alert.created_at"
                        class="shrink-0 text-[12px] tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        {{ formatRelativeTime(alert.created_at) }}
                    </span>
                </li>
            </ul>
        </section>

        <!-- Package Updates -->
        <section
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex flex-wrap items-center justify-between gap-3">
                <div class="flex items-baseline gap-2">
                    <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                        Package updates
                    </h2>
                    <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                        {{
                            selectedPackageView === "dep_prs"
                                ? formatNumber(openDependencyPrs.length)
                                : formatNumber(filteredDependencies.length)
                        }}
                    </span>
                </div>

                <div class="flex flex-wrap items-center gap-2">
                    <SegmentedControl
                        v-model="selectedPackageView"
                        :options="packageViewOptions"
                        label="Package view"
                    />
                    <SegmentedControl
                        v-if="selectedPackageView !== 'dep_prs'"
                        v-model="selectedEcosystem"
                        :options="ecosystemOptions"
                        label="Package ecosystem"
                    />
                </div>
            </div>

            <template v-if="selectedPackageView === 'dep_prs'">
                <UEmpty
                    v-if="openDependencyPrs.length === 0"
                    variant="naked"
                    description="No open dependency update pull requests."
                    :ui="{
                        root: 'py-8',
                        description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                    }"
                />
                <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                    <li
                        v-for="pr in openDependencyPrs"
                        :key="pr.number"
                        class="flex items-center justify-between gap-4 py-3 first:pt-1 last:pb-1"
                    >
                        <div class="min-w-0">
                            <a
                                v-if="pr.url"
                                :href="pr.url"
                                target="_blank"
                                rel="noopener noreferrer"
                                class="block truncate text-[14px] font-medium text-neutral-950 hover:underline dark:text-white"
                            >
                                #{{ pr.number }} {{ pr.title }}
                            </a>
                            <p class="mt-0.5 text-[12px] text-neutral-500 dark:text-neutral-400">
                                {{ pr.author?.login ?? "bot" }} ·
                                {{ formatRelativeTime(pr.updated_at ?? pr.created_at) }}
                            </p>
                        </div>
                        <span
                            v-if="pr.checks"
                            class="inline-flex shrink-0 items-center gap-1.5 text-[12px] text-neutral-600 dark:text-neutral-300"
                        >
                            <span
                                class="h-1.5 w-1.5 rounded-full"
                                :class="checkDotClass(pr.checks.state)"
                            />
                            {{ checkStateLabel(pr.checks.state) }}
                        </span>
                    </li>
                </ul>
            </template>

            <template v-else>
                <div v-if="packagesPending" class="space-y-2.5" aria-hidden="true">
                    <USkeleton class="h-9 w-full rounded" />
                    <USkeleton class="h-9 w-full rounded" />
                    <USkeleton class="h-9 w-full rounded" />
                </div>

                <UEmpty
                    v-else-if="filteredDependencies.length === 0"
                    variant="naked"
                    :description="
                        !packagesSnapshot?.configured
                            ? 'Connect a GitHub App to inspect package manifests.'
                            : selectedPackageView === 'outdated'
                              ? 'All checked direct dependencies are up to date.'
                              : 'No dependencies found.'
                    "
                    :ui="{
                        root: 'py-8',
                        description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                    }"
                />

                <div v-else class="overflow-x-auto">
                    <table class="w-full text-left text-[14px]">
                        <thead>
                            <tr
                                class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                            >
                                <th class="pb-2.5 pr-4 font-medium">Package</th>
                                <th class="hidden pb-2.5 pr-4 font-medium sm:table-cell">
                                    Manifest
                                </th>
                                <th class="pb-2.5 pr-4 text-right font-medium">Current</th>
                                <th class="pb-2.5 pr-4 text-right font-medium">Latest</th>
                                <th class="pb-2.5 text-right font-medium">Status</th>
                            </tr>
                        </thead>
                        <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                            <tr
                                v-for="dep in filteredDependencies"
                                :key="`${dep.manifest}:${dep.name}`"
                                class="[content-visibility:auto] [contain-intrinsic-size:auto_48px]"
                            >
                                <td class="py-2.5 pr-4">
                                    <a
                                        :href="dep.registry_url"
                                        target="_blank"
                                        rel="noopener noreferrer"
                                        class="font-mono text-[13px] font-medium text-neutral-950 hover:underline dark:text-white"
                                    >
                                        {{ dep.name }}
                                    </a>
                                    <p
                                        class="mt-0.5 text-[11px] text-neutral-500 sm:hidden dark:text-neutral-400"
                                    >
                                        {{ dep.manifest }}
                                    </p>
                                </td>
                                <td
                                    class="hidden whitespace-nowrap py-2.5 pr-4 text-[12px] text-neutral-500 sm:table-cell dark:text-neutral-400"
                                >
                                    {{ dep.manifest }}
                                </td>
                                <td
                                    class="whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[12px] tabular-nums text-neutral-600 dark:text-neutral-300"
                                >
                                    {{ dep.current_spec }}
                                </td>
                                <td
                                    class="whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[12px] tabular-nums text-neutral-950 dark:text-white"
                                >
                                    {{ dep.latest_version ?? "-" }}
                                </td>
                                <td class="whitespace-nowrap py-2.5 text-right text-[12px]">
                                    <span
                                        class="inline-block rounded-md px-1.5 py-0.5 font-medium"
                                        :class="updatePillClass(dep.update_kind)"
                                    >
                                        {{ formatPackageUpdateKind(dep.update_kind) }}
                                    </span>
                                </td>
                            </tr>
                        </tbody>
                    </table>
                </div>

                <p
                    v-if="packagesSnapshot?.available"
                    class="mt-4 text-[12px] text-neutral-500 dark:text-neutral-400"
                >
                    Checked {{ packagesSnapshot.manifests_read.join(", ") }}
                    <template v-if="packagesSnapshot.truncated_lookups">
                        · Registry checks capped to stay within Worker subrequest limits
                    </template>
                </p>
            </template>
        </section>

        <!-- CI / Actions Runs -->
        <section
            class="mt-6 rounded-xl border border-neutral-200 bg-white p-5 dark:border-neutral-800 dark:bg-neutral-950"
        >
            <div class="mb-4 flex items-baseline justify-between gap-2">
                <h2 class="text-[14px] font-semibold text-neutral-950 dark:text-white">
                    CI / Actions runs
                </h2>
                <span class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400">
                    {{
                        openSnapshot?.configured
                            ? formatNumber(openSnapshot.ci_runs.length)
                            : "-"
                    }}
                </span>
            </div>

            <div v-if="snapshotPending" class="space-y-2.5" aria-hidden="true">
                <USkeleton class="h-9 w-full rounded" />
                <USkeleton class="h-9 w-full rounded" />
            </div>

            <UEmpty
                v-else-if="!openSnapshot?.configured || openSnapshot.ci_runs.length === 0"
                variant="naked"
                :description="
                    !openSnapshot?.configured
                        ? 'Connect a GitHub App to view workflow runs.'
                        : 'No recent CI runs.'
                "
                :ui="{
                    root: 'py-8',
                    description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                }"
            />

            <div v-else class="overflow-x-auto">
                <table class="w-full text-left text-[14px]">
                    <thead>
                        <tr
                            class="border-b border-neutral-200 text-[13px] text-neutral-500 dark:border-neutral-800 dark:text-neutral-400"
                        >
                            <th class="pb-2.5 pr-4 font-medium">Workflow</th>
                            <th class="pb-2.5 pr-4 font-medium">Status</th>
                            <th class="hidden pb-2.5 pr-4 font-medium sm:table-cell">Branch</th>
                            <th class="hidden pb-2.5 pr-4 text-right font-medium md:table-cell">
                                Duration
                            </th>
                            <th class="pb-2.5 text-right font-medium">Started</th>
                        </tr>
                    </thead>
                    <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <tr
                            v-for="run in openSnapshot.ci_runs"
                            :key="run.id"
                            class="[content-visibility:auto] [contain-intrinsic-size:auto_48px]"
                        >
                            <td class="py-2.5 pr-4">
                                <a
                                    v-if="run.url"
                                    :href="run.url"
                                    target="_blank"
                                    rel="noopener noreferrer"
                                    class="font-medium text-neutral-950 hover:underline dark:text-white"
                                >
                                    {{ run.name }}
                                </a>
                                <span v-else class="font-medium text-neutral-950 dark:text-white">
                                    {{ run.name }}
                                </span>
                                <p
                                    v-if="run.actor || run.event"
                                    class="mt-0.5 text-[12px] text-neutral-500 dark:text-neutral-400"
                                >
                                    {{ [run.actor?.login, run.event].filter(Boolean).join(" · ") }}
                                </p>
                            </td>
                            <td class="whitespace-nowrap py-2.5 pr-4 text-[13px]">
                                <span class="inline-flex items-center gap-1.5">
                                    <span
                                        class="h-1.5 w-1.5 rounded-full"
                                        :class="checkDotClass(run.state)"
                                    />
                                    <span class="text-neutral-800 dark:text-neutral-200">
                                        {{ checkStateLabel(run.state) }}
                                    </span>
                                </span>
                            </td>
                            <td
                                class="hidden whitespace-nowrap py-2.5 pr-4 font-mono text-[12px] text-neutral-600 sm:table-cell dark:text-neutral-300"
                            >
                                {{ run.branch ?? "-" }}
                                <span
                                    v-if="run.sha"
                                    class="ml-1 text-neutral-400 dark:text-neutral-500"
                                >
                                    {{ run.sha.slice(0, 7) }}
                                </span>
                            </td>
                            <td
                                class="hidden whitespace-nowrap py-2.5 pr-4 text-right text-[13px] tabular-nums text-neutral-600 md:table-cell dark:text-neutral-300"
                            >
                                {{
                                    typeof run.duration_seconds === "number"
                                        ? formatDurationSeconds(run.duration_seconds)
                                        : "-"
                                }}
                            </td>
                            <td
                                class="whitespace-nowrap py-2.5 text-right text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                {{ formatRelativeTime(run.started_at) }}
                            </td>
                        </tr>
                    </tbody>
                </table>
            </div>
        </section>
    </AdminPanel>
</template>
