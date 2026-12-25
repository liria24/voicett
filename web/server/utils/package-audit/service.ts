import type { ForgeProvider } from "forges";

import type {
    PackageAuditSummary,
    PackageDependencyItem,
    PackageEcosystem,
    PackageUpdateKind,
    SourceControlPackagesSnapshot,
} from "../../../shared/types/source-control";
import { getEdgeCache } from "../edge-cache";
import type { EnvRecord } from "../env";
import { readSwrCache, scheduleSwrRevalidation, writeSwrCache } from "../source-control-cache";
import { resolveSourceControlConfig } from "../source-control/config";
import type { SourceControlConfig } from "../source-control/config";
import type { FetchLike } from "../voicett/transport";
import {
    MAX_PACKAGE_AUDIT_SUBREQUESTS,
    MAX_REGISTRY_LOOKUPS,
    readRegistryItemMemory,
    runWithConcurrency,
    SubrequestBudget,
} from "./budget-cache";
import type { RegistryLookupResult } from "./budget-cache";
import type { ParsedManifestDependency } from "./manifest-parsers";
import { fetchRepoManifestsViaGraphQL, fetchRepoManifestsViaProvider } from "./manifests-loader";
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
    provider?: ForgeProvider;
    fetchImpl?: FetchLike;
    edgeCache?: Cache | null;
    maxRegistryLookups?: number;
    maxSubrequests?: number;
}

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
    let major = 0;
    let minor = 0;
    let patch = 0;
    let prerelease = 0;
    let upToDate = 0;
    let unknown = 0;

    for (const dep of deps) {
        switch (dep.update_kind) {
            case "major":
                major++;
                break;
            case "minor":
                minor++;
                break;
            case "patch":
                patch++;
                break;
            case "prerelease":
                prerelease++;
                break;
            case "up_to_date":
                upToDate++;
                break;
            default:
                unknown++;
                break;
        }
    }

    return {
        total_direct: deps.length,
        outdated: major + minor + patch,
        major,
        minor,
        patch,
        prerelease,
        up_to_date: upToDate,
        unknown,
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
            : options?.provider || options?.fetchImpl
              ? null
              : getEdgeCache();
    const budget = new SubrequestBudget(options?.maxSubrequests ?? MAX_PACKAGE_AUDIT_SUBREQUESTS);

    const manifestData = options?.provider
        ? await fetchRepoManifestsViaProvider(config, options.provider)
        : await fetchRepoManifestsViaGraphQL(config, nowMs, fetchImpl, options?.waitUntil, budget);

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
        (dep): dep is ParsedManifestDependency & { section: "direct" | "dev" } =>
            dep.section === "direct" || dep.section === "dev",
    );

    const uniqueRegistryByKey = new Map<
        string,
        { key: string; ecosystem: PackageEcosystem; name: string; isDirect: boolean }
    >();
    for (const dep of directDeps) {
        const key = `${dep.ecosystem}:${dep.name}`;
        const existing = uniqueRegistryByKey.get(key);
        if (existing) {
            if (dep.section === "direct") {
                existing.isDirect = true;
            }
        } else {
            uniqueRegistryByKey.set(key, {
                key,
                ecosystem: dep.ecosystem,
                name: dep.name,
                isDirect: dep.section === "direct",
            });
        }
    }

    const lookupByKey = new Map<string, RegistryLookupResult>();
    const uncachedRegistryKeys: Array<{
        key: string;
        ecosystem: PackageEcosystem;
        name: string;
        isDirect: boolean;
    }> = [];

    for (const entry of uniqueRegistryByKey.values()) {
        const memHit = readRegistryItemMemory(entry.key, nowMs);
        if (memHit) {
            lookupByKey.set(entry.key, memHit);
        } else {
            uncachedRegistryKeys.push(entry);
        }
    }

    uncachedRegistryKeys.sort((a, b) => {
        if (a.isDirect !== b.isDirect) {
            return a.isDirect ? -1 : 1;
        }
        const ecoDiff = a.ecosystem.localeCompare(b.ecosystem);
        if (ecoDiff !== 0) {
            return ecoDiff;
        }
        return a.name.localeCompare(b.name);
    });

    const lookupCap = options?.maxRegistryLookups ?? MAX_REGISTRY_LOOKUPS;
    const toLookup = uncachedRegistryKeys.slice(0, Math.max(0, lookupCap));
    let truncated = uncachedRegistryKeys.length > toLookup.length;

    const lookupEntries = await runWithConcurrency(
        toLookup,
        REGISTRY_CONCURRENCY,
        async (target) => {
            const lookup = await lookupLatestVersion(target.ecosystem, target.name, fetchImpl, {
                edgeCache,
                nowMs,
                waitUntil: options?.waitUntil,
                budget,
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

    const dependencies: PackageDependencyItem[] = directDeps.map((dep) => {
        const key = `${dep.ecosystem}:${dep.name}`;
        const lookup = lookupByKey.get(key);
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
        const updateKind = classifyPackageUpdate(
            dep.currentSpec,
            dep.currentVersion,
            lookup.latestVersion,
        );
        return {
            repo: dep.repo,
            manifest: dep.manifest,
            ecosystem: dep.ecosystem,
            name: dep.name,
            section: dep.section,
            current_spec: dep.currentSpec,
            current_version: dep.currentVersion,
            latest_version: lookup.latestVersion,
            update_kind: updateKind,
            registry_url: registryPageUrl(dep.ecosystem, dep.name),
            error: lookup.error,
        };
    });

    dependencies.sort((a, b) => {
        const kindDiff =
            UPDATE_KIND_SORT_ORDER[a.update_kind] - UPDATE_KIND_SORT_ORDER[b.update_kind];
        if (kindDiff !== 0) {
            return kindDiff;
        }
        const repoDiff = a.repo.localeCompare(b.repo);
        if (repoDiff !== 0) {
            return repoDiff;
        }
        return a.name.localeCompare(b.name);
    });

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
            useEdgeCache: !options?.provider && !options?.fetchImpl,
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

    if (!options?.provider && !config.configured) {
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
            useEdgeCache: !options?.provider && !options?.fetchImpl,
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
