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
    SourceControlCiRunItem,
    SourceControlPackagesSnapshot,
    SourceControlRepoSummary,
    SourceControlSnapshot,
    SourceControlThreadItem,
    SourceControlThreadState,
} from "~~/shared/types/source-control";
import {
    formatDurationSeconds,
    formatNumber,
    formatPackageEcosystem,
    formatPackageUpdateKind,
    formatRelativeTime,
    formatRepoShortName,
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

type WorkspaceTab = "pull_requests" | "issues" | "security" | "packages" | "ci";
type SecurityFilter = "all" | "high_plus" | "medium_low";
type PackageViewFilter = "outdated" | "all" | "dep_prs";
type EcosystemFilter = "all" | PackageEcosystem;

const DEFAULT_REPO_SLUGS = [
    "liria24/voicett",
    "liry24/voicevox-go",
    "liry24/voicevox_core",
] as const;

const SNAPSHOT_CACHE_TTL_MS = 120_000;
const PACKAGES_CACHE_TTL_MS = 10 * 60_000;

interface SourceControlInitialPayload {
    snapshot: SourceControlSnapshot | null;
    packages: SourceControlPackagesSnapshot | null;
}

const selectedRepo = ref<string>("all");
const activeTab = ref<WorkspaceTab>("pull_requests");
const selectedThreadState = ref<SourceControlThreadState>("open");
const selectedSecurityFilter = ref<SecurityFilter>("all");
const selectedPackageView = ref<PackageViewFilter>("outdated");
const selectedEcosystem = ref<EcosystemFilter>("all");
const errorMessage = ref<string | null>(null);
const packagesError = ref<string | null>(null);

const threadStateOptions: readonly SegmentedOption<SourceControlThreadState>[] = [
    { value: "open", label: "Open" },
    { value: "closed", label: "Closed" },
];

const securityFilterOptions: readonly SegmentedOption<SecurityFilter>[] = [
    { value: "all", label: "All" },
    { value: "high_plus", label: "Critical & High" },
    { value: "medium_low", label: "Medium & Low" },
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
    { value: "cargo", label: "Cargo" },
];

const reqFetch = useRequestFetch();

// Hydrate directly from 3-tier SWR cache (Memory -> Edge -> D1) during SSR when warm,
// eliminating initial waterfall and layout shift while never blocking SSR on cold cache misses.
const { data: initialData } = await useAsyncData<SourceControlInitialPayload>(
    "admin-source-control-initial",
    async () => {
        const [snap, pkgs] = await Promise.all([
            adminClientCache.isSourceControlFresh("open", SNAPSHOT_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getSourceControl("open"))
                : adminClientCache.dedup("source-control:open:cache-only", () =>
                      reqFetch<SourceControlSnapshot | null>("/api/admin/source-control", {
                          query: { state: "open", cache_only: "1" },
                      }).catch(() => null),
                  ),
            adminClientCache.isSourceControlPackagesFresh(PACKAGES_CACHE_TTL_MS)
                ? Promise.resolve(adminClientCache.getSourceControlPackages())
                : adminClientCache.dedup("source-control:packages:cache-only", () =>
                      reqFetch<SourceControlPackagesSnapshot | null>(
                          "/api/admin/source-control/packages",
                          {
                              query: { cache_only: "1" },
                          },
                      ).catch(() => null),
                  ),
        ]);
        return { snapshot: snap, packages: pkgs };
    },
);

const snapshotsByState = shallowRef<
    Partial<Record<SourceControlThreadState, SourceControlSnapshot>>
>({
    open: initialData.value?.snapshot ?? adminClientCache.getSourceControl("open") ?? undefined,
    closed: adminClientCache.getSourceControl("closed") ?? undefined,
});

const packagesSnapshot = shallowRef<SourceControlPackagesSnapshot | null>(
    initialData.value?.packages ?? adminClientCache.getSourceControlPackages(),
);
const packagesAttempted = ref<boolean>(packagesSnapshot.value !== null);

if (import.meta.client) {
    if (
        initialData.value?.snapshot &&
        !adminClientCache.isSourceControlFresh("open", SNAPSHOT_CACHE_TTL_MS)
    ) {
        adminClientCache.setSourceControl("open", initialData.value.snapshot);
    }
    if (
        initialData.value?.packages &&
        !adminClientCache.isSourceControlPackagesFresh(PACKAGES_CACHE_TTL_MS)
    ) {
        adminClientCache.setSourceControlPackages(initialData.value.packages);
    }
}

const snapshotTask = useAbortableTask();
const packagesTask = useAbortableTask();
let closedPrefetchController: AbortController | null = null;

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

function prefetchThreadState(state: SourceControlThreadState): void {
    if (state === selectedThreadState.value) {
        return;
    }
    if (
        snapshotsByState.value[state] &&
        adminClientCache.isSourceControlFresh(state, SNAPSHOT_CACHE_TTL_MS)
    ) {
        return;
    }
    closedPrefetchController?.abort();
    const controller = new AbortController();
    closedPrefetchController = controller;
    void fetch(`/api/admin/source-control?state=${state}`, { signal: controller.signal })
        .then(async (res) => {
            if (!res.ok || controller.signal.aborted) {
                return;
            }
            const data = (await res.json()) as SourceControlSnapshot;
            if (!controller.signal.aborted) {
                storeSnapshot(data);
            }
        })
        .catch(() => undefined);
}

async function loadSnapshot(state: SourceControlThreadState, force = false): Promise<void> {
    selectedThreadState.value = state;
    errorMessage.value = null;
    const cached = snapshotsByState.value[state] ?? adminClientCache.getSourceControl(state);
    if (
        !force &&
        cached &&
        !cached.stale &&
        adminClientCache.isSourceControlFresh(state, SNAPSHOT_CACHE_TTL_MS)
    ) {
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
                errorMessage.value = null;
                storeSnapshot(data);
            }
        } catch {
            if (isCurrent() && !snapshotsByState.value[state]) {
                errorMessage.value = "Failed to load source control data.";
            }
        }
    });
}

async function loadPackages(force = false): Promise<void> {
    packagesError.value = null;
    const cached = packagesSnapshot.value ?? adminClientCache.getSourceControlPackages();
    if (
        !force &&
        cached &&
        !cached.stale &&
        adminClientCache.isSourceControlPackagesFresh(PACKAGES_CACHE_TTL_MS)
    ) {
        packagesSnapshot.value = cached;
        packagesAttempted.value = true;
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
                packagesError.value = "Failed to load package updates. Try again shortly.";
                return;
            }
            const data = (await res.json()) as SourceControlPackagesSnapshot;
            if (isCurrent()) {
                packagesError.value = null;
                packagesSnapshot.value = data;
                adminClientCache.setSourceControlPackages(data);
            }
        } catch {
            if (isCurrent()) {
                packagesError.value = "Failed to load package updates. Check your connection.";
            }
        } finally {
            if (isCurrent()) {
                packagesAttempted.value = true;
            }
        }
    });
}

async function refreshAll(force = true): Promise<void> {
    errorMessage.value = null;
    packagesError.value = null;
    closedPrefetchController?.abort();
    if (force) {
        const sibling: SourceControlThreadState =
            selectedThreadState.value === "open" ? "closed" : "open";
        adminClientCache.clearSourceControl(sibling);
    }
    await Promise.all([loadSnapshot(selectedThreadState.value, force), loadPackages(force)]);
}

onMounted(() => {
    const needsSnap =
        !snapshotsByState.value.open ||
        snapshotsByState.value.open.stale ||
        !adminClientCache.isSourceControlFresh("open", SNAPSHOT_CACHE_TTL_MS);
    const needsPkgs =
        !packagesSnapshot.value ||
        packagesSnapshot.value.stale ||
        !adminClientCache.isSourceControlPackagesFresh(PACKAGES_CACHE_TTL_MS);

    if (needsSnap || needsPkgs) {
        void Promise.all([
            needsSnap ? loadSnapshot(selectedThreadState.value, false) : Promise.resolve(),
            needsPkgs ? loadPackages(false) : Promise.resolve(),
        ]);
    }
});

onBeforeUnmount(() => {
    closedPrefetchController?.abort();
});

const activeSnapshot = computed<SourceControlSnapshot | null>(
    () => snapshotsByState.value[selectedThreadState.value] ?? null,
);

const openSnapshot = computed<SourceControlSnapshot | null>(
    () => snapshotsByState.value.open ?? activeSnapshot.value,
);

const isLoading = computed(() => snapshotTask.loading.value || packagesTask.loading.value);
// Treat null snapshot consistently across SSR & client hydration as pending (no UEmpty flash).
const snapshotPending = computed(() => activeSnapshot.value === null && !errorMessage.value);
const packagesPending = computed(
    () =>
        packagesSnapshot.value === null &&
        !packagesError.value &&
        (import.meta.server || packagesTask.loading.value || !packagesAttempted.value),
);

const snapshotNowMs = computed<number | undefined>(() => {
    const raw =
        activeSnapshot.value?.fetched_at ??
        openSnapshot.value?.fetched_at ??
        packagesSnapshot.value?.fetched_at;
    const parsed = raw ? Date.parse(raw) : Number.NaN;
    return Number.isFinite(parsed) ? parsed : undefined;
});

const repoSummaries = computed<SourceControlRepoSummary[]>(() => {
    const fromOpen = openSnapshot.value?.repos;
    if (fromOpen && fromOpen.length > 0) {
        return fromOpen;
    }
    return DEFAULT_REPO_SLUGS.map((slug) => {
        const [owner, name] = slug.split("/") as [string, string];
        return {
            owner,
            name,
            full_name: slug,
            url: `https://github.com/${slug}`,
            available: false,
            pull_request_count: 0,
            issue_count: 0,
            security_alert_count: 0,
        };
    });
});

const repoFilterOptions = computed<readonly SegmentedOption<string>[]>(() => [
    { value: "all", label: "All" },
    ...repoSummaries.value.map((r) => ({
        value: r.full_name,
        label: r.name,
    })),
]);

const repoSelectItems = computed(() =>
    repoFilterOptions.value.map((opt) => ({
        value: opt.value,
        label: opt.label,
    })),
);

function toggleRepoSelection(fullName: string): void {
    selectedRepo.value = selectedRepo.value === fullName ? "all" : fullName;
}

function matchesSelectedRepo(repo: string | undefined): boolean {
    if (selectedRepo.value === "all") {
        return true;
    }
    return (repo ?? "").toLowerCase() === selectedRepo.value.toLowerCase();
}

const isMultiRepoScope = computed(() => selectedRepo.value === "all");

const scopedOpenPullRequests = computed<SourceControlThreadItem[]>(() =>
    (openSnapshot.value?.pull_requests ?? []).filter((item) => matchesSelectedRepo(item.repo)),
);

const scopedOpenIssues = computed<SourceControlThreadItem[]>(() =>
    (openSnapshot.value?.issues ?? []).filter((item) => matchesSelectedRepo(item.repo)),
);

const scopedActivePullRequests = computed<SourceControlThreadItem[]>(() =>
    (activeSnapshot.value?.pull_requests ?? []).filter((item) => matchesSelectedRepo(item.repo)),
);

const scopedActiveIssues = computed<SourceControlThreadItem[]>(() =>
    (activeSnapshot.value?.issues ?? []).filter((item) => matchesSelectedRepo(item.repo)),
);

const scopedDependencyPrs = computed<SourceControlThreadItem[]>(() =>
    (openSnapshot.value?.dependency_prs ?? []).filter((item) => matchesSelectedRepo(item.repo)),
);

const scopedCiRuns = computed<SourceControlCiRunItem[]>(() =>
    (openSnapshot.value?.ci_runs ?? []).filter((item) => matchesSelectedRepo(item.repo)),
);

const allMergedSecurityAlerts = computed(() =>
    mergeAndDeduplicateSecurityAlerts(
        openSnapshot.value?.security_alerts ?? [],
        packagesSnapshot.value?.osv_alerts ?? [],
    ),
);

const scopedSecurityAlerts = computed(() =>
    allMergedSecurityAlerts.value.filter((a) => matchesSelectedRepo(a.repo)),
);

const filteredSecurityAlerts = computed(() => {
    const list = scopedSecurityAlerts.value;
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

const scopedDependencies = computed<PackageDependencyItem[]>(() =>
    (packagesSnapshot.value?.dependencies ?? []).filter((dep) => matchesSelectedRepo(dep.repo)),
);

const scopedOutdatedCounts = computed(() => {
    let major = 0;
    let minor = 0;
    let patch = 0;
    for (const dep of scopedDependencies.value) {
        if (dep.update_kind === "major") {
            major++;
        } else if (dep.update_kind === "minor") {
            minor++;
        } else if (dep.update_kind === "patch") {
            patch++;
        }
    }
    return {
        total: scopedDependencies.value.length,
        outdated: major + minor + patch,
        major,
        minor,
        patch,
    };
});

const filteredDependencies = computed<PackageDependencyItem[]>(() =>
    scopedDependencies.value.filter((dep) => {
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
    }),
);

const alertCountByRepo = computed<Map<string, number>>(() => {
    const counts = new Map<string, number>();
    for (const alert of allMergedSecurityAlerts.value) {
        const key = (alert.repo ?? "").toLowerCase();
        if (key) {
            counts.set(key, (counts.get(key) ?? 0) + 1);
        }
    }
    return counts;
});

const outdatedCountByRepo = computed<Map<string, number> | null>(() => {
    if (!packagesSnapshot.value?.available) {
        return null;
    }
    const counts = new Map<string, number>();
    for (const dep of packagesSnapshot.value.dependencies) {
        if (
            dep.update_kind === "major" ||
            dep.update_kind === "minor" ||
            dep.update_kind === "patch"
        ) {
            const key = dep.repo.toLowerCase();
            counts.set(key, (counts.get(key) ?? 0) + 1);
        }
    }
    return counts;
});

const securityCounts = computed(() => {
    let critical = 0;
    let high = 0;
    let medium = 0;
    let low = 0;
    for (const alert of scopedSecurityAlerts.value) {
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
        total: scopedSecurityAlerts.value.length,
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
        return "\u00A0";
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
    if (!openSnapshot.value?.configured) {
        return undefined;
    }
    const failing = scopedOpenPullRequests.value.filter(
        (p) => p.checks?.state === "failure",
    ).length;
    if (failing > 0) {
        return `${failing} failing`;
    }
    const drafts = scopedOpenPullRequests.value.filter((p) => p.is_draft).length;
    return drafts > 0 ? `${drafts} draft` : undefined;
});

const prKpiDetail = computed(() => {
    if (!openSnapshot.value) {
        return "\u00A0";
    }
    if (!openSnapshot.value.configured) {
        return "Not configured";
    }
    const depCount = scopedDependencyPrs.value.length;
    return depCount > 0 ? `${depCount} dependency PRs` : "No dependency PRs";
});

const issueKpiDetail = computed(() => {
    const snap = openSnapshot.value;
    if (!snap) {
        return "\u00A0";
    }
    if (!snap.configured) {
        return "Not configured";
    }
    const scopeLabel =
        selectedRepo.value === "all"
            ? `${repoSummaries.value.length} repositories`
            : selectedRepo.value;
    if (snap.rate_limit) {
        return `${scopeLabel} · ${formatNumber(snap.rate_limit.remaining)} API left`;
    }
    return scopeLabel;
});

const packageKpiDetail = computed(() => {
    const pkg = packagesSnapshot.value;
    if (!pkg) {
        if (packagesError.value) {
            return "Failed to load";
        }
        return packagesPending.value ? "Scanning manifests..." : "\u00A0";
    }
    if (!pkg.configured) {
        return "Not configured";
    }
    const s = scopedOutdatedCounts.value;
    if (s.outdated === 0) {
        return `${formatNumber(s.total)} direct deps up to date`;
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

interface WorkspaceTabItem {
    id: WorkspaceTab;
    label: string;
    count: number | null;
}

const workspaceTabs = computed<WorkspaceTabItem[]>(() => [
    {
        id: "pull_requests",
        label: "Pull requests",
        count: activeSnapshot.value?.configured ? scopedActivePullRequests.value.length : null,
    },
    {
        id: "issues",
        label: "Issues",
        count: activeSnapshot.value?.configured ? scopedActiveIssues.value.length : null,
    },
    {
        id: "security",
        label: "Security",
        count: openSnapshot.value?.configured ? scopedSecurityAlerts.value.length : null,
    },
    {
        id: "packages",
        label: "Packages",
        count: packagesSnapshot.value?.available ? scopedOutdatedCounts.value.outdated : null,
    },
    {
        id: "ci",
        label: "CI runs",
        count: openSnapshot.value?.configured ? scopedCiRuns.value.length : null,
    },
]);

const visibleThreads = computed<SourceControlThreadItem[]>(() =>
    activeTab.value === "issues" ? scopedActiveIssues.value : scopedActivePullRequests.value,
);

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

function severityTextClass(severity: SecuritySeverity): string {
    switch (severity) {
        case "critical":
            return "font-semibold text-rose-700 dark:text-rose-400";
        case "high":
            return "font-medium text-rose-600 dark:text-rose-400";
        case "medium":
            return "font-medium text-amber-700 dark:text-amber-400";
        case "low":
            return "text-neutral-600 dark:text-neutral-300";
        default:
            return "text-neutral-500 dark:text-neutral-400";
    }
}

function severityDotClass(severity: SecuritySeverity): string {
    switch (severity) {
        case "critical":
            return "bg-rose-600";
        case "high":
            return "bg-rose-500";
        case "medium":
            return "bg-amber-500";
        case "low":
            return "bg-neutral-400 dark:bg-neutral-500";
        default:
            return "bg-neutral-300 dark:bg-neutral-700";
    }
}

function updateTextClass(kind: PackageUpdateKind): string {
    switch (kind) {
        case "major":
            return "font-medium text-rose-600 dark:text-rose-400";
        case "minor":
            return "font-medium text-amber-700 dark:text-amber-400";
        case "patch":
            return "font-medium text-emerald-700 dark:text-emerald-400";
        case "prerelease":
            return "text-neutral-600 dark:text-neutral-300";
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

function visibleThreadLabels(thread: SourceControlThreadItem) {
    return thread.labels
        .filter(
            (label) =>
                !(thread.is_dependency_pr && label.name.trim().toLowerCase() === "dependencies"),
        )
        .slice(0, 2);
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
            <div class="hidden md:block">
                <SegmentedControl
                    v-model="selectedRepo"
                    :options="repoFilterOptions"
                    label="Repository scope"
                />
            </div>
            <div class="md:hidden">
                <USelect
                    v-model="selectedRepo"
                    :items="repoSelectItems"
                    value-key="value"
                    label-key="label"
                    color="neutral"
                    variant="outline"
                    size="sm"
                    aria-label="Repository scope"
                    class="w-[136px] bg-white dark:bg-neutral-950"
                />
            </div>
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
            description="Configure a GitHub App via FORGES_GITHUB_APP_ID, FORGES_GITHUB_PRIVATE_KEY, and FORGES_GITHUB_INSTALLATION_ID to enable Source Control."
            class="mb-6 bg-white dark:bg-neutral-950"
        />

        <UAlert
            v-else-if="activeSnapshot?.error"
            color="warning"
            variant="subtle"
            title="Partial repository data."
            :description="activeSnapshot.error"
            class="mb-6"
        />

        <StatGrid :cols="4">
            <StatCard
                label="Open PRs"
                :value="
                    openSnapshot?.configured
                        ? formatNumber(scopedOpenPullRequests.length)
                        : '-'
                "
                :meta="prKpiMeta"
                :detail="prKpiDetail"
            />
            <StatCard
                label="Open Issues"
                :value="openSnapshot?.configured ? formatNumber(scopedOpenIssues.length) : '-'"
                :meta="
                    selectedRepo !== 'all'
                        ? repoSummaries.find((r) => r.full_name === selectedRepo)?.default_branch
                        : `${repoSummaries.length} repos`
                "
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
                        ? formatNumber(scopedOutdatedCounts.outdated)
                        : '-'
                "
                meta="Go · npm · Cargo"
                :detail="packageKpiDetail"
            />
        </StatGrid>

        <!-- Fixed-geometry 3-repository overview & scope selector strip (zero CLS) -->
        <div
            class="mt-6 grid grid-cols-1 gap-px overflow-hidden rounded-xl border border-neutral-200 bg-neutral-200 md:grid-cols-3 dark:border-neutral-800 dark:bg-neutral-800"
            role="region"
            aria-label="Monitored repositories"
        >
            <div
                v-for="repo in repoSummaries"
                :key="repo.full_name"
                class="group relative flex min-h-[82px] flex-col justify-between transition-colors duration-150"
                :class="
                    selectedRepo === repo.full_name
                        ? 'bg-neutral-100/90 dark:bg-neutral-900'
                        : 'bg-white hover:bg-neutral-50 dark:bg-neutral-950 dark:hover:bg-neutral-900/60'
                "
            >
                <button
                    type="button"
                    :aria-pressed="selectedRepo === repo.full_name"
                    class="flex h-full w-full cursor-pointer flex-col justify-between p-4 pr-10 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-neutral-900 dark:focus-visible:ring-white"
                    @click="toggleRepoSelection(repo.full_name)"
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
                            class="shrink-0 text-[13px] text-neutral-500 dark:text-neutral-400"
                        >
                            {{ repo.owner }}
                        </span>
                    </div>

                    <p
                        class="mt-2 w-full truncate text-[13px] tabular-nums"
                        :class="
                            repo.error
                                ? 'text-amber-700 dark:text-amber-400'
                                : 'text-neutral-500 dark:text-neutral-400'
                        "
                        :title="repo.error"
                    >
                        <template v-if="snapshotPending">
                            Loading repository status...
                        </template>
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
                            {{
                                formatNumber(
                                    alertCountByRepo.get(repo.full_name.toLowerCase()) ?? 0,
                                )
                            }}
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
                    class="absolute right-3 top-3 inline-flex items-center rounded p-1 text-neutral-400 transition-colors duration-150 hover:text-neutral-950 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-900 dark:text-neutral-500 dark:hover:text-white dark:focus-visible:ring-white"
                    :aria-label="`Open ${repo.full_name} on GitHub`"
                >
                    <UIcon name="i-ph-arrow-up-right" class="size-4" />
                </a>
            </div>
        </div>

        <!-- Unified Tabbed Workspace (prevents cross-section cumulative layout shift) -->
        <section
            class="mt-6 flex min-h-[420px] flex-col rounded-xl border border-neutral-200 bg-white dark:border-neutral-800 dark:bg-neutral-950"
        >
            <!-- Tab bar & active view filters -->
            <div
                class="flex flex-col justify-between gap-3 border-b border-neutral-200 px-5 pt-3 sm:flex-row sm:items-center dark:border-neutral-800"
            >
                <div
                    role="tablist"
                    aria-label="Source Control views"
                    class="-mb-px flex items-center gap-5 overflow-x-auto"
                >
                    <button
                        v-for="tab in workspaceTabs"
                        :key="tab.id"
                        type="button"
                        role="tab"
                        :aria-selected="activeTab === tab.id"
                        class="inline-flex shrink-0 items-baseline gap-1.5 border-b-2 pb-3 pt-1 text-[14px] font-medium transition-colors duration-150 focus-visible:outline-none"
                        :class="
                            activeTab === tab.id
                                ? 'border-neutral-950 text-neutral-950 dark:border-white dark:text-white'
                                : 'border-transparent text-neutral-500 hover:text-neutral-900 dark:text-neutral-400 dark:hover:text-neutral-100'
                        "
                        @click="activeTab = tab.id"
                    >
                        <span>{{ tab.label }}</span>
                        <span
                            class="text-[13px] tabular-nums"
                            :class="
                                activeTab === tab.id
                                    ? 'text-neutral-600 dark:text-neutral-300'
                                    : 'text-neutral-400 dark:text-neutral-500'
                            "
                        >
                            {{ tab.count !== null ? formatNumber(tab.count) : "-" }}
                        </span>
                    </button>
                </div>

                <div class="flex min-h-8 shrink-0 flex-wrap items-center gap-2 pb-3 sm:pb-2.5">
                    <SegmentedControl
                        v-if="activeTab === 'pull_requests' || activeTab === 'issues'"
                        :model-value="selectedThreadState"
                        :options="threadStateOptions"
                        label="Thread state"
                        @update:model-value="loadSnapshot($event)"
                        @hover="prefetchThreadState($event)"
                    />
                    <SegmentedControl
                        v-else-if="activeTab === 'security'"
                        v-model="selectedSecurityFilter"
                        :options="securityFilterOptions"
                        label="Filter security severity"
                    />
                    <template v-else-if="activeTab === 'packages'">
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
                    </template>
                    <span
                        v-else-if="activeTab === 'ci'"
                        class="text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                    >
                        Latest workflow runs
                    </span>
                </div>
            </div>

            <!-- Workspace body -->
            <div class="flex-1 p-5">
                <!-- Pull requests & Issues -->
                <template v-if="activeTab === 'pull_requests' || activeTab === 'issues'">
                    <div v-if="snapshotPending" class="space-y-3" aria-hidden="true">
                        <USkeleton v-for="n in 5" :key="n" class="h-14 w-full rounded-lg" />
                    </div>

                    <div
                        v-else-if="errorMessage && !activeSnapshot"
                        class="flex flex-col items-center justify-center gap-3 py-14"
                    >
                        <UEmpty
                            variant="naked"
                            :description="errorMessage"
                            :ui="{
                                root: 'p-0',
                                description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                            }"
                        />
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-arrows-clockwise"
                            label="Retry"
                            :loading="snapshotTask.loading.value"
                            class="bg-white dark:bg-neutral-950"
                            @click="loadSnapshot(selectedThreadState, true)"
                        />
                    </div>

                    <UEmpty
                        v-else-if="
                            (activeSnapshot !== null && !activeSnapshot.configured) ||
                            visibleThreads.length === 0
                        "
                        variant="naked"
                        :description="
                            activeSnapshot !== null && !activeSnapshot.configured
                                ? 'Connect a GitHub App to inspect pull requests and issues.'
                                : activeTab === 'pull_requests'
                                  ? `No ${selectedThreadState} pull requests in this scope.`
                                  : `No ${selectedThreadState} issues in this scope.`
                        "
                        :ui="{
                            root: 'py-16',
                            description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                        }"
                    />

                    <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <li
                            v-for="thread in visibleThreads"
                            :key="`${thread.repo}:${thread.kind}:${thread.number}`"
                            class="flex flex-col justify-between gap-2 py-3.5 first:pt-0.5 last:pb-0.5 sm:flex-row sm:items-center sm:gap-4"
                        >
                            <div class="min-w-0 flex-1">
                                <div class="flex items-center gap-2">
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
                                        class="truncate text-[14px] font-medium text-neutral-950 transition-colors duration-150 hover:underline dark:text-white"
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
                                        class="shrink-0 text-[13px] text-neutral-500 dark:text-neutral-400"
                                    >
                                        (Draft)
                                    </span>
                                </div>

                                <div
                                    class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 pl-6 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                                >
                                    <span class="font-mono text-neutral-700 dark:text-neutral-300">
                                        {{
                                            isMultiRepoScope
                                                ? `${formatRepoShortName(thread.repo)}#${thread.number}`
                                                : `#${thread.number}`
                                        }}
                                    </span>
                                    <template v-if="thread.author">
                                        <span aria-hidden="true">·</span>
                                        <span>{{ thread.author.login }}</span>
                                    </template>
                                    <template v-if="thread.is_dependency_pr">
                                        <span aria-hidden="true">·</span>
                                        <span class="text-amber-700 dark:text-amber-400">
                                            Dependencies
                                        </span>
                                    </template>
                                    <template v-if="thread.head_branch && thread.base_branch">
                                        <span aria-hidden="true">·</span>
                                        <span class="max-w-60 truncate font-mono text-[12px]">
                                            {{ thread.head_branch }} → {{ thread.base_branch }}
                                        </span>
                                    </template>
                                    <template
                                        v-for="label in visibleThreadLabels(thread)"
                                        :key="label.name"
                                    >
                                        <span aria-hidden="true">·</span>
                                        <span class="inline-flex items-center gap-1">
                                            <span
                                                v-if="safeHexColor(label.color)"
                                                class="h-1.5 w-1.5 rounded-full"
                                                :style="{
                                                    backgroundColor: safeHexColor(label.color),
                                                }"
                                            />
                                            <span>{{ label.name }}</span>
                                        </span>
                                    </template>
                                    <span aria-hidden="true">·</span>
                                    <span>
                                        {{
                                            formatRelativeTime(
                                                thread.updated_at ?? thread.created_at,
                                                snapshotNowMs,
                                            )
                                        }}
                                    </span>
                                </div>
                            </div>

                            <div
                                v-if="thread.checks"
                                class="flex shrink-0 items-center gap-1.5 pl-6 text-[13px] text-neutral-600 sm:pl-0 dark:text-neutral-300"
                            >
                                <span
                                    class="h-1.5 w-1.5 rounded-full"
                                    :class="checkDotClass(thread.checks.state)"
                                />
                                <span>{{ checkStateLabel(thread.checks.state) }}</span>
                                <span
                                    v-if="
                                        typeof thread.checks.total === 'number' &&
                                        thread.checks.total > 0
                                    "
                                    class="tabular-nums text-neutral-400 dark:text-neutral-500"
                                >
                                    ({{ thread.checks.total }})
                                </span>
                            </div>
                        </li>
                    </ul>
                </template>

                <!-- Security Alerts -->
                <template v-else-if="activeTab === 'security'">
                    <div
                        v-if="allScannerStatuses.length > 0"
                        class="mb-4 flex flex-wrap items-center gap-x-4 gap-y-1.5 border-b border-neutral-100 pb-3 text-[13px] text-neutral-600 dark:border-neutral-900 dark:text-neutral-300"
                    >
                        <UTooltip
                            v-for="scanner in allScannerStatuses"
                            :key="scanner.source"
                            :text="
                                scanner.detail ??
                                `${formatSecuritySource(scanner.source)}: ${scanner.count} open`
                            "
                        >
                            <span class="inline-flex items-center gap-1.5 tabular-nums">
                                <span
                                    class="h-1.5 w-1.5 rounded-full"
                                    :class="scannerDotClass(scanner.status)"
                                />
                                <span>{{ formatSecuritySource(scanner.source) }}</span>
                                <span class="text-neutral-400 dark:text-neutral-500">
                                    {{ scanner.status === "ok" ? scanner.count : "-" }}
                                </span>
                            </span>
                        </UTooltip>
                    </div>

                    <div
                        v-if="snapshotPending && packagesPending"
                        class="space-y-3"
                        aria-hidden="true"
                    >
                        <USkeleton v-for="n in 4" :key="n" class="h-14 w-full rounded-lg" />
                    </div>

                    <div
                        v-else-if="
                            errorMessage && !openSnapshot && filteredSecurityAlerts.length === 0
                        "
                        class="flex flex-col items-center justify-center gap-3 py-14"
                    >
                        <UEmpty
                            variant="naked"
                            :description="errorMessage"
                            :ui="{
                                root: 'p-0',
                                description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                            }"
                        />
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-arrows-clockwise"
                            label="Retry"
                            :loading="isLoading"
                            class="bg-white dark:bg-neutral-950"
                            @click="refreshAll(true)"
                        />
                    </div>

                    <UEmpty
                        v-else-if="filteredSecurityAlerts.length === 0"
                        variant="naked"
                        :description="
                            openSnapshot !== null && !openSnapshot.configured
                                ? 'Connect a GitHub App to inspect security alerts.'
                                : 'No matching security alerts in this scope.'
                        "
                        :ui="{
                            root: 'py-16',
                            description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                        }"
                    />

                    <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                        <li
                            v-for="alert in filteredSecurityAlerts"
                            :key="alert.id"
                            class="flex flex-col justify-between gap-2 py-3.5 first:pt-0.5 last:pb-0.5 sm:flex-row sm:items-start sm:gap-4"
                        >
                            <div class="min-w-0 flex-1">
                                <div class="flex flex-wrap items-center gap-2">
                                    <span
                                        class="inline-flex shrink-0 items-center gap-1.5 text-[13px]"
                                        :class="severityTextClass(alert.severity)"
                                    >
                                        <span
                                            class="h-1.5 w-1.5 rounded-full"
                                            :class="severityDotClass(alert.severity)"
                                        />
                                        <span>{{ formatSecuritySeverity(alert.severity) }}</span>
                                    </span>
                                    <a
                                        v-if="alert.url"
                                        :href="alert.url"
                                        target="_blank"
                                        rel="noopener noreferrer"
                                        class="text-[14px] font-medium text-neutral-950 transition-colors duration-150 hover:underline dark:text-white"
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
                                    class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                                >
                                    <template v-if="isMultiRepoScope && alert.repo">
                                        <span class="font-medium text-neutral-700 dark:text-neutral-300">
                                            {{ formatRepoShortName(alert.repo) }}
                                        </span>
                                        <span aria-hidden="true">·</span>
                                    </template>
                                    <span>{{ formatSecuritySource(alert.source) }}</span>
                                    <template v-if="alert.package_name">
                                        <span aria-hidden="true">·</span>
                                        <span class="font-mono text-neutral-700 dark:text-neutral-300">
                                            {{ alert.package_name }}
                                        </span>
                                    </template>
                                    <template v-if="alert.ecosystem">
                                        <span>{{ formatPackageEcosystem(alert.ecosystem) }}</span>
                                    </template>
                                    <template v-if="alert.installed_version">
                                        <span aria-hidden="true">·</span>
                                        <span>{{ alert.installed_version }}</span>
                                    </template>
                                    <template v-if="alert.fixed_version">
                                        <span aria-hidden="true">→</span>
                                        <span
                                            class="font-medium text-emerald-700 dark:text-emerald-400"
                                        >
                                            fix {{ alert.fixed_version }}
                                        </span>
                                    </template>
                                    <template v-if="alert.advisory_ids.length > 0">
                                        <span aria-hidden="true">·</span>
                                        <span class="font-mono text-[12px]">
                                            {{ alert.advisory_ids.slice(0, 2).join(", ") }}
                                        </span>
                                    </template>
                                </div>
                            </div>

                            <span
                                v-if="alert.created_at"
                                class="shrink-0 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                            >
                                {{ formatRelativeTime(alert.created_at, snapshotNowMs) }}
                            </span>
                        </li>
                    </ul>
                </template>

                <!-- Package Updates -->
                <template v-else-if="activeTab === 'packages'">
                    <template v-if="selectedPackageView === 'dep_prs'">
                        <div v-if="snapshotPending" class="space-y-3" aria-hidden="true">
                            <USkeleton v-for="n in 4" :key="n" class="h-12 w-full rounded-lg" />
                        </div>

                        <div
                            v-else-if="errorMessage && !openSnapshot"
                            class="flex flex-col items-center justify-center gap-3 py-14"
                        >
                            <UEmpty
                                variant="naked"
                                :description="errorMessage"
                                :ui="{
                                    root: 'p-0',
                                    description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                                }"
                            />
                            <UButton
                                color="neutral"
                                variant="outline"
                                size="sm"
                                icon="i-ph-arrows-clockwise"
                                label="Retry"
                                :loading="snapshotTask.loading.value"
                                class="bg-white dark:bg-neutral-950"
                                @click="loadSnapshot('open', true)"
                            />
                        </div>

                        <UEmpty
                            v-else-if="
                                (openSnapshot !== null && !openSnapshot.configured) ||
                                scopedDependencyPrs.length === 0
                            "
                            variant="naked"
                            :description="
                                openSnapshot !== null && !openSnapshot.configured
                                    ? 'Connect a GitHub App to inspect dependency pull requests.'
                                    : 'No open dependency update pull requests.'
                            "
                            :ui="{
                                root: 'py-16',
                                description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                            }"
                        />

                        <ul v-else class="divide-y divide-neutral-100 dark:divide-neutral-900">
                            <li
                                v-for="pr in scopedDependencyPrs"
                                :key="`${pr.repo}:${pr.number}`"
                                class="flex items-center justify-between gap-4 py-3 first:pt-0.5 last:pb-0.5"
                            >
                                <div class="min-w-0">
                                    <a
                                        v-if="pr.url"
                                        :href="pr.url"
                                        target="_blank"
                                        rel="noopener noreferrer"
                                        class="block truncate text-[14px] font-medium text-neutral-950 transition-colors duration-150 hover:underline dark:text-white"
                                    >
                                        {{ pr.title }}
                                    </a>
                                    <p
                                        class="mt-0.5 text-[13px] tabular-nums text-neutral-500 dark:text-neutral-400"
                                    >
                                        <span class="font-mono text-neutral-700 dark:text-neutral-300">
                                            {{
                                                isMultiRepoScope
                                                    ? `${formatRepoShortName(pr.repo)}#${pr.number}`
                                                    : `#${pr.number}`
                                            }}
                                        </span>
                                        · {{ pr.author?.login ?? "bot" }} ·
                                        {{
                                            formatRelativeTime(
                                                pr.updated_at ?? pr.created_at,
                                                snapshotNowMs,
                                            )
                                        }}
                                    </p>
                                </div>
                                <span
                                    v-if="pr.checks"
                                    class="inline-flex shrink-0 items-center gap-1.5 text-[13px] text-neutral-600 dark:text-neutral-300"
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
                        <UAlert
                            v-if="packagesError && packagesSnapshot"
                            color="warning"
                            variant="subtle"
                            :description="packagesError"
                            class="mb-4"
                        >
                            <template #actions>
                                <UButton
                                    color="neutral"
                                    variant="outline"
                                    size="xs"
                                    icon="i-ph-arrows-clockwise"
                                    label="Retry"
                                    :loading="packagesTask.loading.value"
                                    @click="loadPackages(true)"
                                />
                            </template>
                        </UAlert>

                        <div v-if="packagesPending" class="space-y-3" aria-hidden="true">
                            <USkeleton v-for="n in 6" :key="n" class="h-10 w-full rounded" />
                        </div>

                        <div
                            v-else-if="packagesError && !packagesSnapshot"
                            class="flex flex-col items-center justify-center gap-3 py-14"
                        >
                            <UEmpty
                                variant="naked"
                                :description="packagesError"
                                :ui="{
                                    root: 'p-0',
                                    description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                                }"
                            />
                            <UButton
                                color="neutral"
                                variant="outline"
                                size="sm"
                                icon="i-ph-arrows-clockwise"
                                label="Retry"
                                :loading="packagesTask.loading.value"
                                class="bg-white dark:bg-neutral-950"
                                @click="loadPackages(true)"
                            />
                        </div>

                        <UEmpty
                            v-else-if="
                                (packagesSnapshot !== null && !packagesSnapshot.configured) ||
                                filteredDependencies.length === 0
                            "
                            variant="naked"
                            :description="
                                packagesSnapshot !== null && !packagesSnapshot.configured
                                    ? 'Connect a GitHub App to inspect package manifests.'
                                    : selectedPackageView === 'outdated'
                                      ? 'All checked direct dependencies are up to date.'
                                      : 'No dependencies found in this scope.'
                            "
                            :ui="{
                                root: 'py-16',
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
                                            Source
                                        </th>
                                        <th class="pb-2.5 pr-4 text-right font-medium">Current</th>
                                        <th class="pb-2.5 pr-4 text-right font-medium">Latest</th>
                                        <th class="pb-2.5 text-right font-medium">Status</th>
                                    </tr>
                                </thead>
                                <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                                    <tr
                                        v-for="dep in filteredDependencies"
                                        :key="`${dep.repo}:${dep.manifest}:${dep.name}`"
                                    >
                                        <td class="py-2.5 pr-4">
                                            <a
                                                :href="dep.registry_url"
                                                target="_blank"
                                                rel="noopener noreferrer"
                                                class="font-mono text-[13px] font-medium text-neutral-950 transition-colors duration-150 hover:underline dark:text-white"
                                            >
                                                {{ dep.name }}
                                            </a>
                                            <p
                                                class="mt-0.5 text-[13px] text-neutral-500 sm:hidden dark:text-neutral-400"
                                            >
                                                {{
                                                    isMultiRepoScope
                                                        ? `${formatRepoShortName(dep.repo)} · ${dep.manifest}`
                                                        : dep.manifest
                                                }}
                                            </p>
                                        </td>
                                        <td
                                            class="hidden whitespace-nowrap py-2.5 pr-4 text-[13px] text-neutral-500 sm:table-cell dark:text-neutral-400"
                                        >
                                            <span
                                                v-if="isMultiRepoScope"
                                                class="text-neutral-700 dark:text-neutral-300"
                                            >
                                                {{ formatRepoShortName(dep.repo) }}
                                            </span>
                                            <span v-if="isMultiRepoScope" aria-hidden="true">
                                                ·
                                            </span>
                                            <span>{{ dep.manifest }}</span>
                                            <span aria-hidden="true"> · </span>
                                            <span>{{ formatPackageEcosystem(dep.ecosystem) }}</span>
                                        </td>
                                        <td
                                            class="whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[13px] tabular-nums text-neutral-600 dark:text-neutral-300"
                                        >
                                            {{ dep.current_spec }}
                                        </td>
                                        <td
                                            class="whitespace-nowrap py-2.5 pr-4 text-right font-mono text-[13px] tabular-nums text-neutral-950 dark:text-white"
                                        >
                                            {{ dep.latest_version ?? "-" }}
                                        </td>
                                        <td
                                            class="whitespace-nowrap py-2.5 text-right text-[13px]"
                                            :class="updateTextClass(dep.update_kind)"
                                        >
                                            {{ formatPackageUpdateKind(dep.update_kind) }}
                                        </td>
                                    </tr>
                                </tbody>
                            </table>
                        </div>

                        <p
                            v-if="packagesSnapshot?.available"
                            class="mt-4 border-t border-neutral-100 pt-3 text-[13px] text-neutral-500 dark:border-neutral-900 dark:text-neutral-400"
                        >
                            Checked {{ packagesSnapshot.manifests_read.join(", ") }}
                            <template v-if="packagesSnapshot.truncated_lookups">
                                · Registry lookups capped to stay within Worker subrequest budget
                            </template>
                        </p>
                    </template>
                </template>

                <!-- CI / Actions Runs -->
                <template v-else-if="activeTab === 'ci'">
                    <div v-if="snapshotPending" class="space-y-3" aria-hidden="true">
                        <USkeleton v-for="n in 5" :key="n" class="h-10 w-full rounded" />
                    </div>

                    <div
                        v-else-if="errorMessage && !openSnapshot"
                        class="flex flex-col items-center justify-center gap-3 py-14"
                    >
                        <UEmpty
                            variant="naked"
                            :description="errorMessage"
                            :ui="{
                                root: 'p-0',
                                description: 'text-[13px] text-neutral-500 dark:text-neutral-400',
                            }"
                        />
                        <UButton
                            color="neutral"
                            variant="outline"
                            size="sm"
                            icon="i-ph-arrows-clockwise"
                            label="Retry"
                            :loading="snapshotTask.loading.value"
                            class="bg-white dark:bg-neutral-950"
                            @click="loadSnapshot('open', true)"
                        />
                    </div>

                    <UEmpty
                        v-else-if="
                            (openSnapshot !== null && !openSnapshot.configured) ||
                            scopedCiRuns.length === 0
                        "
                        variant="naked"
                        :description="
                            openSnapshot !== null && !openSnapshot.configured
                                ? 'Connect a GitHub App to view workflow runs.'
                                : 'No recent CI runs in this scope.'
                        "
                        :ui="{
                            root: 'py-16',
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
                                    <th class="hidden pb-2.5 pr-4 font-medium sm:table-cell">
                                        Branch
                                    </th>
                                    <th
                                        class="hidden pb-2.5 pr-4 text-right font-medium md:table-cell"
                                    >
                                        Duration
                                    </th>
                                    <th class="pb-2.5 text-right font-medium">Started</th>
                                </tr>
                            </thead>
                            <tbody class="divide-y divide-neutral-100 dark:divide-neutral-900">
                                <tr v-for="run in scopedCiRuns" :key="run.id">
                                    <td class="py-2.5 pr-4">
                                        <a
                                            v-if="run.url"
                                            :href="run.url"
                                            target="_blank"
                                            rel="noopener noreferrer"
                                            class="font-medium text-neutral-950 transition-colors duration-150 hover:underline dark:text-white"
                                        >
                                            {{ run.name }}
                                        </a>
                                        <span
                                            v-else
                                            class="font-medium text-neutral-950 dark:text-white"
                                        >
                                            {{ run.name }}
                                        </span>
                                        <p
                                            class="mt-0.5 text-[13px] text-neutral-500 dark:text-neutral-400"
                                        >
                                            <template v-if="isMultiRepoScope">
                                                <span
                                                    class="text-neutral-700 dark:text-neutral-300"
                                                >
                                                    {{ formatRepoShortName(run.repo) }}
                                                </span>
                                                <span
                                                    v-if="run.actor || run.event"
                                                    aria-hidden="true"
                                                >
                                                    ·
                                                </span>
                                            </template>
                                            {{
                                                [run.actor?.login, run.event]
                                                    .filter(Boolean)
                                                    .join(" · ")
                                            }}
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
                                        class="hidden whitespace-nowrap py-2.5 pr-4 font-mono text-[13px] text-neutral-600 sm:table-cell dark:text-neutral-300"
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
                                        {{ formatRelativeTime(run.started_at, snapshotNowMs) }}
                                    </td>
                                </tr>
                            </tbody>
                        </table>
                    </div>
                </template>
            </div>
        </section>
    </AdminPanel>
</template>
