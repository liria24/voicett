import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from "vue";
import type { SegmentedOption } from "~/components/SegmentedControl.vue";
import { adminClientCache } from "~/utils/admin-cache";
import type {
    PackageDependencyItem,
    PackageEcosystem,
    SecurityScannerStatus,
    SourceControlCiRunItem,
    SourceControlPackagesSnapshot,
    SourceControlRepoSummary,
    SourceControlSnapshot,
    SourceControlThreadItem,
    SourceControlThreadState,
} from "~~/shared/types/source-control";
import { formatNumber } from "~~/shared/utils/format";
import { mergeAndDeduplicateSecurityAlerts } from "~~/shared/utils/security-alerts";

export type WorkspaceTab = "pull_requests" | "issues" | "security" | "packages" | "ci";
export type SecurityFilter = "all" | "high_plus" | "medium_low";
export type PackageViewFilter = "outdated" | "all" | "dep_prs";
export type EcosystemFilter = "all" | PackageEcosystem;

export interface WorkspaceTabItem {
    id: WorkspaceTab;
    label: string;
    count: number | null;
}

const DEFAULT_REPO_SLUGS = [
    "liria24/voicett",
    "liry24/voicevox-go",
    "liry24/voicevox_core",
] as const;

const SNAPSHOT_CACHE_TTL_MS = 120_000;
const PACKAGES_CACHE_TTL_MS = 10 * 60_000;

export const THREAD_STATE_OPTIONS: readonly SegmentedOption<SourceControlThreadState>[] = [
    { value: "open", label: "Open" },
    { value: "closed", label: "Closed" },
];

export const SECURITY_FILTER_OPTIONS: readonly SegmentedOption<SecurityFilter>[] = [
    { value: "all", label: "All" },
    { value: "high_plus", label: "Critical & High" },
    { value: "medium_low", label: "Medium & Low" },
];

export const PACKAGE_VIEW_OPTIONS: readonly SegmentedOption<PackageViewFilter>[] = [
    { value: "outdated", label: "Outdated" },
    { value: "all", label: "All" },
    { value: "dep_prs", label: "Dep PRs" },
];

export const ECOSYSTEM_FILTER_OPTIONS: readonly SegmentedOption<EcosystemFilter>[] = [
    { value: "all", label: "All" },
    { value: "go", label: "Go" },
    { value: "npm", label: "npm" },
    { value: "cargo", label: "Cargo" },
];

interface SourceControlInitialPayload {
    snapshot: SourceControlSnapshot | null;
    packages: SourceControlPackagesSnapshot | null;
}

export async function useSourceControlData() {
    const selectedRepo = ref<string>("all");
    const activeTab = ref<WorkspaceTab>("pull_requests");
    const selectedThreadState = ref<SourceControlThreadState>("open");
    const selectedSecurityFilter = ref<SecurityFilter>("all");
    const selectedPackageView = ref<PackageViewFilter>("outdated");
    const selectedEcosystem = ref<EcosystemFilter>("all");
    const errorMessage = ref<string | null>(null);
    const packagesError = ref<string | null>(null);

    const reqFetch = useRequestFetch();
    const { handleAuthFailure } = useAdminAuth();
    const snapshotTask = useAbortableTask();
    const packagesTask = useAbortableTask();
    let closedPrefetchController: AbortController | null = null;

    // Hydrate directly from 3-tier SWR cache (Memory -> Edge -> D1) during SSR when warm,
    // eliminating initial waterfall and layout shift while never blocking SSR on cold cache misses.
    const initialDataAsync = useAsyncData<SourceControlInitialPayload>(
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
        open: adminClientCache.getSourceControl("open") ?? undefined,
        closed: adminClientCache.getSourceControl("closed") ?? undefined,
    });

    const packagesSnapshot = shallowRef<SourceControlPackagesSnapshot | null>(
        adminClientCache.getSourceControlPackages(),
    );
    const packagesAttempted = ref<boolean>(packagesSnapshot.value !== null);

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

    // Register lifecycle hooks synchronously BEFORE awaiting `initialDataAsync`.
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

    const { data: initialData } = await initialDataAsync;
    if (initialData.value?.snapshot) {
        snapshotsByState.value = {
            ...snapshotsByState.value,
            open: initialData.value.snapshot,
        };
        seedClientCache(
            initialData.value.snapshot,
            () => adminClientCache.isSourceControlFresh("open", SNAPSHOT_CACHE_TTL_MS),
            (v) => adminClientCache.setSourceControl("open", v),
        );
    }
    if (initialData.value?.packages) {
        packagesSnapshot.value = initialData.value.packages;
        packagesAttempted.value = true;
        seedClientCache(
            initialData.value.packages,
            () => adminClientCache.isSourceControlPackagesFresh(PACKAGES_CACHE_TTL_MS),
            (v) => adminClientCache.setSourceControlPackages(v),
        );
    }

    const activeSnapshot = computed<SourceControlSnapshot | null>(
        () => snapshotsByState.value[selectedThreadState.value] ?? null,
    );

    const openSnapshot = computed<SourceControlSnapshot | null>(
        () => snapshotsByState.value.open ?? activeSnapshot.value,
    );

    const isLoading = computed(() => snapshotTask.loading.value || packagesTask.loading.value);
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
        (activeSnapshot.value?.pull_requests ?? []).filter((item) =>
            matchesSelectedRepo(item.repo),
        ),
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

    return {
        selectedRepo,
        activeTab,
        selectedThreadState,
        selectedSecurityFilter,
        selectedPackageView,
        selectedEcosystem,
        errorMessage,
        packagesError,
        activeSnapshot,
        openSnapshot,
        packagesSnapshot,
        isLoading,
        snapshotLoading: snapshotTask.loading,
        packagesLoading: packagesTask.loading,
        snapshotPending,
        packagesPending,
        snapshotNowMs,
        repoSummaries,
        repoFilterOptions,
        isMultiRepoScope,
        scopedOpenPullRequests,
        scopedOpenIssues,
        scopedDependencyPrs,
        scopedCiRuns,
        filteredSecurityAlerts,
        allScannerStatuses,
        scopedOutdatedCounts,
        filteredDependencies,
        alertCountByRepo,
        outdatedCountByRepo,
        securityCounts,
        securityDot,
        securityDetail,
        prKpiMeta,
        prKpiDetail,
        issueKpiDetail,
        packageKpiDetail,
        workspaceTabs,
        visibleThreads,
        toggleRepoSelection,
        prefetchThreadState,
        loadSnapshot,
        loadPackages,
        refreshAll,
    };
}
