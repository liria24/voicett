import type {
    PackageAuditSummary,
    PackageDependencyItem,
    PackageEcosystem,
    PackageUpdateKind,
    SourceControlPackagesSnapshot,
} from "../../../shared/types/source-control";
import { getEdgeCache } from "../edge-cache";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";
import { readSwrCache, scheduleSwrRevalidation, writeSwrCache } from "../source-control-cache";
import { resolveSourceControlConfig } from "../source-control/config";
import type { SourceControlConfig } from "../source-control/config";
import {
    MAX_PACKAGE_AUDIT_SUBREQUESTS,
    MAX_REGISTRY_LOOKUPS,
    readRegistryItemMemory,
    runWithConcurrency,
    SubrequestBudget,
} from "./budget-cache";
import type { RegistryLookupResult } from "./budget-cache";
import type { ParsedManifestDependency } from "./manifest-parsers";
import { fetchRepoManifestsViaGraphQL } from "./manifests-loader";
import { queryOsvVulnerabilities } from "./osv-client";
import { lookupLatestVersion, registryPageUrl } from "./registry-client";
import { classifyPackageUpdate } from "./semver";

export const PACKAGE_AUDIT_CACHE_TTL_MS = 6 * 60 * 60 * 1000; // 6 hours
export const PACKAGE_AUDIT_DEGRADED_CACHE_TTL_MS = 5 * 60 * 1000; // 5 minutes for partial failures
export const PACKAGE_AUDIT_STALE_GRACE_MS = 48 * 60 * 60 * 1000; // 48 hours SWR grace
const REGISTRY_CONCURRENCY = 12;

const UPDATE_KIND_SORT_ORDER: Record<PackageUpdateKind, number> = {
    major: 0,
    minor: 1,
    patch: 2,
    prerelease: 3,
    up_to_date: 4,
    unknown: 5,
};

export interface FetchSourceControlPackagesOptions {
    refresh?: boolean;
    revalidate?: boolean;
    nowMs?: number;
    waitUntil?: (promise: Promise<unknown>) => void;
    fetchImpl?: FetchLike;
    edgeCache?: Cache | null;
    maxRegistryLookups?: number;
    maxSubrequests?: number;
}

type DirectManifestDependency = ParsedManifestDependency & { section: "direct" | "dev" };

function emptyPackageSummary(): PackageAuditSummary {
    return {
        total_direct: 0,
        outdated: 0,
        major: 0,
        minor: 0,
        patch: 0,
        prerelease: 0,
        up_to_date: 0,
        unknown: 0,
        osv_vulnerabilities: 0,
    };
}

function isDegradedPackageSnapshot(snapshot: SourceControlPackagesSnapshot): boolean {
    if (snapshot.error || snapshot.osv_status.status === "error") {
        return true;
    }
    if (
        snapshot.osv_status.incomplete === true &&
        (snapshot.osv_status.detail ?? "").toLowerCase().includes("failed")
    ) {
        return true;
    }
    if (snapshot.dependencies.length === 0) {
        return false;
    }
    let lookupErrors = 0;
    for (const dep of snapshot.dependencies) {
        if (dep.error && dep.error !== "Skipped to stay within subrequest budget") {
            lookupErrors++;
        }
    }
    return lookupErrors / snapshot.dependencies.length > 0.25;
}

function buildPackagesCacheKey(config: SourceControlConfig): string {
    return config.repos.map((r) => r.fullName.toLowerCase()).join(",");
}

export function summarizeDependencies(
    deps: readonly PackageDependencyItem[],
    osvCount: number,
): PackageAuditSummary {
    const counts: Record<PackageUpdateKind, number> = {
        major: 0,
        minor: 0,
        patch: 0,
        prerelease: 0,
        up_to_date: 0,
        unknown: 0,
    };

    for (const dep of deps) {
        counts[dep.update_kind]++;
    }

    return {
        total_direct: deps.length,
        outdated: counts.major + counts.minor + counts.patch,
        major: counts.major,
        minor: counts.minor,
        patch: counts.patch,
        prerelease: counts.prerelease,
        up_to_date: counts.up_to_date,
        unknown: counts.unknown,
        osv_vulnerabilities: osvCount,
    };
}

export async function readCachedSourceControlPackagesSnapshot(
    env: EnvRecord,
    options?: {
        nowMs?: number;
        revalidate?: boolean;
        useMemoryCache?: boolean;
        useEdgeCache?: boolean;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<SourceControlPackagesSnapshot | null> {
    const nowMs = options?.nowMs ?? Date.now();
    const config = resolveSourceControlConfig(env);
    if (!config.configured) {
        return null;
    }
    const cacheKey = buildPackagesCacheKey(config);
    const hit = await readSwrCache<SourceControlPackagesSnapshot>({
        namespace: "packages",
        key: cacheKey,
        nowMs,
        staleGraceMs: PACKAGE_AUDIT_STALE_GRACE_MS,
        env,
        useMemoryCache: options?.useMemoryCache ?? true,
        useEdgeCache: options?.useEdgeCache ?? true,
        waitUntil: options?.waitUntil,
    });
    if (!hit) {
        return null;
    }
    if (hit.stale && options?.revalidate === true && options?.waitUntil) {
        scheduleSwrRevalidation({
            namespace: "packages",
            key: cacheKey,
            nowMs,
            env,
            waitUntil: options.waitUntil,
            task: () =>
                fetchSourceControlPackagesSnapshot(env, {
                    refresh: true,
                    nowMs,
                    waitUntil: options.waitUntil,
                }),
        });
    }
    return {
        ...hit.value,
        cached: true,
        stale: hit.stale,
    };
}

async function resolveRegistryLookups(
    directDeps: readonly DirectManifestDependency[],
    fetchImpl: FetchLike,
    options: {
        edgeCache: Cache | null;
        nowMs: number;
        waitUntil?: (promise: Promise<unknown>) => void;
        budget: SubrequestBudget;
        maxRegistryLookups: number;
    },
): Promise<{ lookupByKey: Map<string, RegistryLookupResult>; truncated: boolean }> {
    const uniqueByKey = new Map<
        string,
        { key: string; ecosystem: PackageEcosystem; name: string; isDirect: boolean }
    >();
    for (const dep of directDeps) {
        const key = `${dep.ecosystem}:${dep.name}`;
        const existing = uniqueByKey.get(key);
        if (existing) {
            if (dep.section === "direct") {
                existing.isDirect = true;
            }
        } else {
            uniqueByKey.set(key, {
                key,
                ecosystem: dep.ecosystem,
                name: dep.name,
                isDirect: dep.section === "direct",
            });
        }
    }

    const lookupByKey = new Map<string, RegistryLookupResult>();
    const uncached: Array<{
        key: string;
        ecosystem: PackageEcosystem;
        name: string;
        isDirect: boolean;
    }> = [];

    for (const entry of uniqueByKey.values()) {
        const memHit = readRegistryItemMemory(entry.key, options.nowMs);
        if (memHit) {
            lookupByKey.set(entry.key, memHit);
        } else {
            uncached.push(entry);
        }
    }

    uncached.sort((a, b) => {
        if (a.isDirect !== b.isDirect) {
            return a.isDirect ? -1 : 1;
        }
        return a.ecosystem.localeCompare(b.ecosystem) || a.name.localeCompare(b.name);
    });

    const toLookup = uncached.slice(0, Math.max(0, options.maxRegistryLookups));
    let truncated = uncached.length > toLookup.length;

    const lookupEntries = await runWithConcurrency(
        toLookup,
        REGISTRY_CONCURRENCY,
        async (target) => {
            const lookup = await lookupLatestVersion(target.ecosystem, target.name, fetchImpl, {
                edgeCache: options.edgeCache,
                nowMs: options.nowMs,
                waitUntil: options.waitUntil,
                budget: options.budget,
            });
            return { key: target.key, lookup };
        },
    );

    for (const entry of lookupEntries) {
        if (entry.lookup.budgetExhausted) {
            truncated = true;
        } else {
            lookupByKey.set(entry.key, entry.lookup);
        }
    }

    return { lookupByKey, truncated };
}

function buildSortedDependencyItems(
    directDeps: readonly DirectManifestDependency[],
    lookupByKey: ReadonlyMap<string, RegistryLookupResult>,
): PackageDependencyItem[] {
    const dependencies: PackageDependencyItem[] = directDeps.map((dep) => {
        const lookup = lookupByKey.get(`${dep.ecosystem}:${dep.name}`);
        if (!lookup) {
            return {
                repo: dep.repo,
                manifest: dep.manifest,
                ecosystem: dep.ecosystem,
                name: dep.name,
                section: dep.section,
                current_spec: dep.currentSpec,
                current_version: dep.currentVersion,
                latest_version: null,
                update_kind: "unknown",
                registry_url: registryPageUrl(dep.ecosystem, dep.name),
                error: "Skipped to stay within subrequest budget",
            };
        }
        return {
            repo: dep.repo,
            manifest: dep.manifest,
            ecosystem: dep.ecosystem,
            name: dep.name,
            section: dep.section,
            current_spec: dep.currentSpec,
            current_version: dep.currentVersion,
            latest_version: lookup.latestVersion,
            update_kind: classifyPackageUpdate(
                dep.currentSpec,
                dep.currentVersion,
                lookup.latestVersion,
            ),
            registry_url: registryPageUrl(dep.ecosystem, dep.name),
            error: lookup.error,
        };
    });

    dependencies.sort(
        (a, b) =>
            UPDATE_KIND_SORT_ORDER[a.update_kind] - UPDATE_KIND_SORT_ORDER[b.update_kind] ||
            a.repo.localeCompare(b.repo) ||
            a.name.localeCompare(b.name),
    );
    return dependencies;
}

async function fetchLiveSourceControlPackagesSnapshot(
    env: EnvRecord,
    config: SourceControlConfig,
    nowMs: number,
    options?: FetchSourceControlPackagesOptions,
): Promise<SourceControlPackagesSnapshot> {
    const fetchedAt = new Date(nowMs).toISOString();
    const fetchImpl = options?.fetchImpl ?? fetch;
    const edgeCache =
        options?.edgeCache !== undefined
            ? options.edgeCache
            : options?.fetchImpl
              ? null
              : getEdgeCache();
    const budget = new SubrequestBudget(options?.maxSubrequests ?? MAX_PACKAGE_AUDIT_SUBREQUESTS);

    const manifestData = await fetchRepoManifestsViaGraphQL(
        config,
        nowMs,
        fetchImpl,
        options?.waitUntil,
        budget,
    );

    if (manifestData.manifestsRead.length === 0) {
        return {
            configured: true,
            available: false,
            fetched_at: fetchedAt,
            cached: false,
            error:
                manifestData.errors.join(" · ") ||
                "Failed to read package manifests from repositories.",
            repo: config.repoFullName,
            repos: config.repos.map((r) => r.fullName),
            manifests_read: [],
            summary: emptyPackageSummary(),
            dependencies: [],
            osv_alerts: [],
            osv_status: { source: "osv", status: "unavailable", count: 0 },
            truncated_lookups: false,
        };
    }

    const osvResult = await queryOsvVulnerabilities(manifestData.parsed, fetchImpl, {
        edgeCache,
        nowMs,
        waitUntil: options?.waitUntil,
        budget,
    });

    const directDeps = manifestData.parsed.filter(
        (dep): dep is DirectManifestDependency => dep.section === "direct" || dep.section === "dev",
    );

    const { lookupByKey, truncated } = await resolveRegistryLookups(directDeps, fetchImpl, {
        edgeCache,
        nowMs,
        waitUntil: options?.waitUntil,
        budget,
        maxRegistryLookups: options?.maxRegistryLookups ?? MAX_REGISTRY_LOOKUPS,
    });

    const dependencies = buildSortedDependencyItems(directDeps, lookupByKey);

    const snapshot: SourceControlPackagesSnapshot = {
        configured: true,
        available: true,
        fetched_at: fetchedAt,
        cached: false,
        stale: false,
        error: manifestData.errors.length > 0 ? manifestData.errors.join(" · ") : undefined,
        repo: config.repoFullName,
        repos: config.repos.map((r) => r.fullName),
        manifests_read: manifestData.manifestsRead,
        summary: summarizeDependencies(dependencies, osvResult.alerts.length),
        dependencies,
        osv_alerts: osvResult.alerts,
        osv_status: osvResult.status,
        truncated_lookups: truncated,
    };

    const ttlMs = isDegradedPackageSnapshot(snapshot)
        ? PACKAGE_AUDIT_DEGRADED_CACHE_TTL_MS
        : PACKAGE_AUDIT_CACHE_TTL_MS;

    if (options?.maxRegistryLookups !== 0) {
        writeSwrCache({
            namespace: "packages",
            key: buildPackagesCacheKey(config),
            value: snapshot,
            nowMs,
            ttlMs,
            staleGraceMs: PACKAGE_AUDIT_STALE_GRACE_MS,
            env,
            useEdgeCache: !options?.fetchImpl,
            waitUntil: options?.waitUntil,
        });
    }

    return snapshot;
}

export function filterPackageUpdatesSnapshot(
    snapshot: SourceControlPackagesSnapshot,
    options?: { repo?: string; outdatedOnly?: boolean },
): SourceControlPackagesSnapshot {
    const repoFilter = options?.repo?.trim().toLowerCase();
    const outdatedOnly = options?.outdatedOnly === true;
    if (!repoFilter && !outdatedOnly) {
        return snapshot;
    }
    const filteredDeps = snapshot.dependencies.filter((dep) => {
        if (repoFilter && dep.repo.toLowerCase() !== repoFilter) {
            return false;
        }
        if (outdatedOnly) {
            return (
                dep.update_kind === "major" ||
                dep.update_kind === "minor" ||
                dep.update_kind === "patch"
            );
        }
        return true;
    });
    const filteredAlerts = repoFilter
        ? snapshot.osv_alerts.filter((a) => (a.repo ?? "").toLowerCase() === repoFilter)
        : snapshot.osv_alerts;
    const filteredRepos = repoFilter
        ? snapshot.repos.filter((r) => r.toLowerCase() === repoFilter)
        : snapshot.repos;
    const filteredManifests = repoFilter
        ? snapshot.manifests_read.filter((m) => {
              const lower = m.toLowerCase();
              const shortRepo = repoFilter.includes("/")
                  ? repoFilter.slice(repoFilter.indexOf("/") + 1)
                  : repoFilter;
              return lower.startsWith(`${repoFilter}/`) || lower.startsWith(`${shortRepo}/`);
          })
        : snapshot.manifests_read;
    return {
        ...snapshot,
        repos: filteredRepos,
        manifests_read: filteredManifests,
        summary: summarizeDependencies(filteredDeps, filteredAlerts.length),
        dependencies: filteredDeps,
        osv_alerts: filteredAlerts,
        osv_status: {
            ...snapshot.osv_status,
            count: filteredAlerts.length,
        },
    };
}

export async function fetchSourceControlPackagesSnapshot(
    env: EnvRecord,
    options?: FetchSourceControlPackagesOptions,
): Promise<SourceControlPackagesSnapshot> {
    const nowMs = options?.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();
    const config = resolveSourceControlConfig(env);

    if (!config.configured) {
        return {
            configured: false,
            available: false,
            fetched_at: fetchedAt,
            cached: false,
            error: config.error,
            missing_env: config.missingEnv,
            repo: config.repoFullName,
            repos: config.repos.map((r) => r.fullName),
            manifests_read: [],
            summary: emptyPackageSummary(),
            dependencies: [],
            osv_alerts: [],
            osv_status: { source: "osv", status: "unavailable", count: 0 },
            truncated_lookups: false,
        };
    }

    const cacheKey = buildPackagesCacheKey(config);
    if (!options?.refresh) {
        const hit = await readSwrCache<SourceControlPackagesSnapshot>({
            namespace: "packages",
            key: cacheKey,
            nowMs,
            staleGraceMs: PACKAGE_AUDIT_STALE_GRACE_MS,
            env,
            useEdgeCache: !options?.fetchImpl,
            waitUntil: options?.waitUntil,
        });
        if (hit) {
            if (hit.stale && options?.revalidate !== false) {
                scheduleSwrRevalidation({
                    namespace: "packages",
                    key: cacheKey,
                    nowMs,
                    env,
                    waitUntil: options?.waitUntil,
                    task: () =>
                        fetchLiveSourceControlPackagesSnapshot(env, config, nowMs, {
                            ...options,
                            refresh: true,
                        }),
                });
            }
            return {
                ...hit.value,
                cached: true,
                stale: hit.stale,
            };
        }
    }

    return fetchLiveSourceControlPackagesSnapshot(env, config, nowMs, options);
}
