import type { FetchLike as ForgeFetchLike, ForgeProvider } from "forges";

import type {
    SecurityScannerStatus,
    SourceControlCiRunItem,
    SourceControlRateLimit,
    SourceControlRepoInfo,
    SourceControlRepoSummary,
    SourceControlSecurityAlert,
    SourceControlSnapshot,
    SourceControlThreadItem,
    SourceControlThreadState,
} from "../../../shared/types/source-control";
import { sortSecurityAlertsBySeverity } from "../../../shared/utils/security-alerts";
import { getEdgeCache } from "../edge-cache";
import type { EnvRecord } from "../env";
import {
    readSwrCache,
    resetSourceControlTierCacheForTest,
    scheduleSwrRevalidation,
    writeSwrCache,
} from "../source-control-cache";
import {
    buildSnapshotCacheKey,
    createGitHubUserAgentFetch,
    resolveSourceControlConfig,
    SOURCE_CONTROL_CACHE_TTL_MS,
    SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS,
    SOURCE_CONTROL_STALE_GRACE_MS,
    SourceControlError,
} from "./config";
import type { RepoSlug, SourceControlConfig } from "./config";
import {
    clearGitHubAuthCaches,
    createConditionalGitHubRestFetch,
    createSourceControlProvider,
    getCachedInstallationAuth,
    makeRepoRef,
} from "./github-auth";
import { fetchOwnerReposViaGraphQL } from "./github-graphql";
import { fetchRepoActionsRunsRest, fetchRepoRestSecurityAlerts } from "./github-rest";
import { aggregateScannerStatuses, getErrorName, sortCiRunsDesc, sortThreadsDesc } from "./mappers";
import { fetchSingleRepoViaProvider } from "./provider-adapter";
import {
    clearRepoCommonCaches,
    commonRepoCacheKey,
    invalidateSourceControlSnapshotCache,
    readCommonRepoCache,
    writeCommonRepoCache,
} from "./repo-cache";
import type { CommonRepoSlice } from "./repo-cache";

export interface FetchSourceControlOptions {
    state?: SourceControlThreadState;
    refresh?: boolean;
    revalidate?: boolean;
    nowMs?: number;
    waitUntil?: (promise: Promise<unknown>) => void;
    provider?: ForgeProvider;
    fetchImpl?: ForgeFetchLike;
}

export interface CreateRepositoryIssueInput {
    title: string;
    body: string;
    labels?: string[];
}

export interface CreatedRepositoryIssue {
    repo: string;
    number: number;
    url: string;
    title: string;
    created_at: string;
}

export function resetSourceControlCacheForTest(): void {
    clearRepoCommonCaches();
    clearGitHubAuthCaches();
    resetSourceControlTierCacheForTest();
}

/**
 * Fast cache-only read (Memory -> Edge -> D1) used by SSR `useAsyncData` so cached snapshots
 * hydrate directly in the initial HTML with zero layout shift while cache misses never block SSR.
 */
export async function readCachedSourceControlSnapshot(
    env: EnvRecord,
    options?: {
        state?: SourceControlThreadState;
        nowMs?: number;
        revalidate?: boolean;
        useMemoryCache?: boolean;
        useEdgeCache?: boolean;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<SourceControlSnapshot | null> {
    const state = options?.state ?? "open";
    const nowMs = options?.nowMs ?? Date.now();
    const config = resolveSourceControlConfig(env);
    if (!config.configured) {
        return null;
    }
    const cacheKey = buildSnapshotCacheKey(config, state);
    const hit = await readSwrCache<SourceControlSnapshot>({
        namespace: "snapshot",
        key: cacheKey,
        nowMs,
        staleGraceMs: SOURCE_CONTROL_STALE_GRACE_MS,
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
            namespace: "snapshot",
            key: cacheKey,
            nowMs,
            env,
            waitUntil: options.waitUntil,
            task: () =>
                fetchSourceControlSnapshot(env, {
                    state,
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

async function fetchLiveSourceControlSnapshot(
    env: EnvRecord,
    config: SourceControlConfig,
    state: SourceControlThreadState,
    nowMs: number,
    options?: FetchSourceControlOptions,
): Promise<SourceControlSnapshot> {
    const fetchedAt = new Date(nowMs).toISOString();
    const edgeCache = options?.provider || options?.fetchImpl ? null : getEdgeCache();

    const allSummaries: SourceControlRepoSummary[] = [];
    const allPullRequests: SourceControlThreadItem[] = [];
    const allIssues: SourceControlThreadItem[] = [];
    const allCiRuns: SourceControlCiRunItem[] = [];
    const allSecurityAlerts: SourceControlSecurityAlert[] = [];
    const allSecuritySources: SecurityScannerStatus[] = [];
    const repoErrors: string[] = [];
    let rateLimit: SourceControlRateLimit | undefined;

    if (options?.provider) {
        const results = await Promise.all(
            config.repos.map((repo) =>
                fetchSingleRepoViaProvider(
                    options.provider!,
                    repo,
                    state,
                    fetchedAt,
                    nowMs,
                    options.refresh === true,
                    config.appId,
                ),
            ),
        );
        for (const r of results) {
            allSummaries.push(r.summary);
            allPullRequests.push(...r.pullRequests);
            allIssues.push(...r.issues);
            allCiRuns.push(...r.ciRuns);
            allSecurityAlerts.push(...r.securityAlerts);
            allSecuritySources.push(...r.securitySources);
            if (!rateLimit && r.rateLimit) {
                rateLimit = r.rateLimit;
            }
            if (r.error) {
                repoErrors.push(`${r.summary.name}: ${r.error}`);
            }
        }
    } else {
        const fetchImpl = createGitHubUserAgentFetch(options?.fetchImpl);
        const reposByOwner = new Map<string, RepoSlug[]>();
        for (const repo of config.repos) {
            const ownerKey = repo.owner.toLowerCase();
            const bucket = reposByOwner.get(ownerKey) ?? [];
            bucket.push(repo);
            reposByOwner.set(ownerKey, bucket);
        }

        const summaryByRepo = new Map<string, SourceControlRepoSummary>();

        await Promise.all(
            Array.from(reposByOwner.values()).map(async (ownerRepos) => {
                const firstRepo = ownerRepos[0]!;
                let token: string;
                let installationId: number;
                try {
                    const auth = await getCachedInstallationAuth(config, {
                        fetchImpl: options?.fetchImpl,
                        waitUntil: options?.waitUntil,
                        nowMs,
                        repo: firstRepo,
                    });
                    token = auth.token;
                    installationId = auth.installationId;
                } catch (err) {
                    console.warn(
                        "[source-control] failed to authenticate owner installation",
                        firstRepo.owner,
                        err,
                    );
                    const msg =
                        err instanceof SourceControlError && err.code === "github_app_not_installed"
                            ? err.message
                            : `Failed to authenticate for ${firstRepo.owner}`;
                    for (const repo of ownerRepos) {
                        summaryByRepo.set(repo.fullName, {
                            owner: repo.owner,
                            name: repo.name,
                            full_name: repo.fullName,
                            url: `https://github.com/${repo.fullName}`,
                            available: false,
                            error: msg,
                            pull_request_count: 0,
                            issue_count: 0,
                            security_alert_count: 0,
                        });
                        repoErrors.push(`${repo.name}: ${msg}`);
                    }
                    return;
                }

                const cachedCommonByRepo = new Map<string, CommonRepoSlice | null>();
                if (options?.refresh === true) {
                    for (const repo of ownerRepos) {
                        cachedCommonByRepo.set(repo.fullName, null);
                    }
                } else {
                    const loaded = await Promise.all(
                        ownerRepos.map(async (repo) => ({
                            fullName: repo.fullName,
                            slice: await readCommonRepoCache(
                                commonRepoCacheKey(config.appId, repo.fullName),
                                edgeCache,
                                nowMs,
                            ),
                        })),
                    );
                    for (const entry of loaded) {
                        cachedCommonByRepo.set(entry.fullName, entry.slice);
                    }
                }

                const uncachedCommonRepos = ownerRepos.filter(
                    (repo) => !cachedCommonByRepo.get(repo.fullName),
                );
                const needDependabot = uncachedCommonRepos.length > 0;

                const gqlPromise = fetchOwnerReposViaGraphQL(
                    ownerRepos,
                    state,
                    needDependabot,
                    token,
                    fetchImpl,
                );

                const restFetchImpl = createConditionalGitHubRestFetch(
                    config.appId!,
                    installationId,
                    options?.fetchImpl,
                );

                const restCommonPromise = Promise.all(
                    uncachedCommonRepos.map(async (repo) => {
                        const [ciRes, codeScanRes, secretScanRes] = await Promise.all([
                            fetchRepoActionsRunsRest(repo, token, restFetchImpl),
                            fetchRepoRestSecurityAlerts(
                                repo,
                                "code_scanning",
                                token,
                                restFetchImpl,
                                edgeCache,
                                nowMs,
                                options?.waitUntil,
                            ),
                            fetchRepoRestSecurityAlerts(
                                repo,
                                "secret",
                                token,
                                restFetchImpl,
                                edgeCache,
                                nowMs,
                                options?.waitUntil,
                            ),
                        ]);
                        return { repo, ciRes, codeScanRes, secretScanRes };
                    }),
                );

                const [gqlResult, restCommonList] = await Promise.all([
                    gqlPromise,
                    restCommonPromise,
                ]);

                if (gqlResult.rateLimit && !rateLimit) {
                    rateLimit = gqlResult.rateLimit;
                }

                const restByRepo = new Map(
                    restCommonList.map((entry) => [entry.repo.fullName, entry]),
                );

                for (const repo of ownerRepos) {
                    const gqlRepo = gqlResult.repos.get(repo.fullName);
                    const cachedCommon = cachedCommonByRepo.get(repo.fullName) ?? null;
                    const rest = restByRepo.get(repo.fullName);

                    const baseInfo: SourceControlRepoInfo = gqlRepo?.info ??
                        cachedCommon?.repo ?? {
                            owner: repo.owner,
                            name: repo.name,
                            full_name: repo.fullName,
                            url: `https://github.com/${repo.fullName}`,
                        };

                    const prs = gqlRepo?.pullRequests ?? [];
                    const issues = gqlRepo?.issues ?? [];
                    const errors: string[] = [];
                    if (gqlResult.fatalError) {
                        errors.push(gqlResult.fatalError);
                    }
                    if (gqlRepo?.error) {
                        errors.push(gqlRepo.error);
                    }

                    let ciRuns: SourceControlCiRunItem[];
                    let secAlerts: SourceControlSecurityAlert[];
                    let secSources: SecurityScannerStatus[];
                    let ciOk: boolean;

                    if (cachedCommon && !rest) {
                        ciRuns = cachedCommon.ci_runs;
                        secAlerts = cachedCommon.security_alerts;
                        secSources = cachedCommon.security_sources;
                        ciOk = cachedCommon.ci_ok;
                    } else {
                        ciRuns = rest?.ciRes.runs ?? [];
                        ciOk = rest?.ciRes.ok ?? false;
                        if (rest?.ciRes.error) {
                            errors.push(rest.ciRes.error);
                        }
                        secAlerts = sortSecurityAlertsBySeverity([
                            ...(gqlRepo?.dependabotAlerts ?? []),
                            ...(rest?.codeScanRes.alerts ?? []),
                            ...(rest?.secretScanRes.alerts ?? []),
                        ]);
                        secSources = [
                            gqlRepo?.dependabotStatus ?? {
                                source: "github_dependabot",
                                status: "unavailable",
                                count: 0,
                            },
                            rest?.codeScanRes.status ?? {
                                source: "github_code_scanning",
                                status: "unavailable",
                                count: 0,
                            },
                            rest?.secretScanRes.status ?? {
                                source: "github_secret_scanning",
                                status: "unavailable",
                                count: 0,
                            },
                        ];

                        if (!gqlResult.fatalError && (!gqlRepo?.error || ciOk)) {
                            const hasCommonError =
                                Boolean(gqlRepo?.error) ||
                                Boolean(rest?.ciRes.error) ||
                                secSources.some((s) => s.status === "error");
                            writeCommonRepoCache(
                                commonRepoCacheKey(config.appId, repo.fullName),
                                {
                                    fetched_at: fetchedAt,
                                    repo: baseInfo,
                                    repo_ok: Boolean(gqlRepo && !gqlRepo.error),
                                    ci_runs: ciRuns,
                                    ci_ok: ciOk,
                                    ci_rate_limit: gqlResult.rateLimit,
                                    security_alerts: secAlerts,
                                    security_sources: secSources,
                                    errors: [],
                                },
                                hasCommonError
                                    ? SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS
                                    : SOURCE_CONTROL_CACHE_TTL_MS,
                                edgeCache,
                                nowMs,
                                options?.waitUntil,
                            );
                        }
                    }

                    const available = Boolean((gqlRepo && !gqlRepo.error) || ciOk);
                    const errorText = errors.length > 0 ? errors.join(" · ") : undefined;
                    if (errorText) {
                        repoErrors.push(`${repo.name}: ${errorText}`);
                    }

                    summaryByRepo.set(repo.fullName, {
                        ...baseInfo,
                        available,
                        error: errorText,
                        pull_request_count: prs.length,
                        issue_count: issues.length,
                        security_alert_count: secAlerts.length,
                        security_sources: secSources,
                        latest_ci_state: ciRuns[0]?.state,
                    });

                    allPullRequests.push(...prs);
                    allIssues.push(...issues);
                    allCiRuns.push(...ciRuns);
                    allSecurityAlerts.push(...secAlerts);
                    allSecuritySources.push(...secSources);
                }
            }),
        );

        for (const repo of config.repos) {
            const summary = summaryByRepo.get(repo.fullName);
            if (summary) {
                allSummaries.push(summary);
            }
        }
    }

    sortThreadsDesc(allPullRequests);
    sortThreadsDesc(allIssues);
    sortCiRunsDesc(allCiRuns);
    const sortedAlerts = sortSecurityAlertsBySeverity(allSecurityAlerts);
    const aggregatedSources = aggregateScannerStatuses(allSecuritySources);
    const dependencyPrs = allPullRequests.filter((pr) => pr.is_dependency_pr);

    const primarySummary = allSummaries[0];
    const primaryRepo: SourceControlRepoInfo = primarySummary
        ? {
              owner: primarySummary.owner,
              name: primarySummary.name,
              full_name: primarySummary.full_name,
              default_branch: primarySummary.default_branch,
              visibility: primarySummary.visibility,
              url: primarySummary.url,
              open_issues_count: primarySummary.open_issues_count,
          }
        : {
              owner: config.repoOwner,
              name: config.repoName,
              full_name: config.repoFullName,
              url: `https://github.com/${config.repoFullName}`,
          };

    const available = allSummaries.some((s) => s.available);
    const snapshot: SourceControlSnapshot = {
        configured: true,
        available,
        can_write: !config.readOnly,
        fetched_at: fetchedAt,
        cached: false,
        stale: false,
        error: repoErrors.length > 0 ? repoErrors.join(" · ") : undefined,
        state,
        repo: primaryRepo,
        repos: allSummaries,
        rate_limit: rateLimit,
        pull_requests: allPullRequests,
        issues: allIssues,
        dependency_prs: dependencyPrs,
        ci_runs: allCiRuns,
        security_alerts: sortedAlerts,
        security_sources: aggregatedSources,
    };

    if (available) {
        const isDegraded =
            Boolean(snapshot.error) ||
            snapshot.repos.some((r) => !r.available || Boolean(r.error)) ||
            snapshot.security_sources.some((s) => s.status === "error");
        writeSwrCache({
            namespace: "snapshot",
            key: buildSnapshotCacheKey(config, state),
            value: snapshot,
            nowMs,
            ttlMs: isDegraded ? SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS : SOURCE_CONTROL_CACHE_TTL_MS,
            staleGraceMs: SOURCE_CONTROL_STALE_GRACE_MS,
            env,
            useEdgeCache: !options?.provider && !options?.fetchImpl,
            waitUntil: options?.waitUntil,
        });
    }

    return snapshot;
}

export async function fetchSourceControlSnapshot(
    env: EnvRecord,
    options?: FetchSourceControlOptions,
): Promise<SourceControlSnapshot> {
    const state = options?.state ?? "open";
    const nowMs = options?.nowMs ?? Date.now();
    const fetchedAt = new Date(nowMs).toISOString();
    const config = resolveSourceControlConfig(env);

    const baseRepo: SourceControlRepoInfo = {
        owner: config.repoOwner,
        name: config.repoName,
        full_name: config.repoFullName,
        url: `https://github.com/${config.repoFullName}`,
    };

    if (!options?.provider && !config.configured) {
        return {
            configured: false,
            available: false,
            can_write: false,
            fetched_at: fetchedAt,
            cached: false,
            error: config.error,
            missing_env: config.missingEnv,
            state,
            repo: baseRepo,
            repos: config.repos.map((r) => ({
                owner: r.owner,
                name: r.name,
                full_name: r.fullName,
                url: `https://github.com/${r.fullName}`,
                available: false,
                pull_request_count: 0,
                issue_count: 0,
                security_alert_count: 0,
            })),
            pull_requests: [],
            issues: [],
            dependency_prs: [],
            ci_runs: [],
            security_alerts: [],
            security_sources: [],
        };
    }

    const cacheKey = buildSnapshotCacheKey(config, state);
    if (!options?.refresh) {
        const hit = await readSwrCache<SourceControlSnapshot>({
            namespace: "snapshot",
            key: cacheKey,
            nowMs,
            staleGraceMs: SOURCE_CONTROL_STALE_GRACE_MS,
            env,
            useEdgeCache: !options?.provider && !options?.fetchImpl,
            waitUntil: options?.waitUntil,
        });
        if (hit) {
            if (hit.stale && options?.revalidate !== false) {
                scheduleSwrRevalidation({
                    namespace: "snapshot",
                    key: cacheKey,
                    nowMs,
                    env,
                    waitUntil: options?.waitUntil,
                    task: () =>
                        fetchLiveSourceControlSnapshot(env, config, state, nowMs, {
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

    return fetchLiveSourceControlSnapshot(env, config, state, nowMs, options);
}

export async function createRepositoryIssue(
    env: EnvRecord,
    input: CreateRepositoryIssueInput,
    options?: {
        provider?: ForgeProvider;
        waitUntil?: (promise: Promise<unknown>) => void;
    },
): Promise<CreatedRepositoryIssue> {
    const config = resolveSourceControlConfig(env);
    if (!options?.provider && !config.configured) {
        throw new SourceControlError(
            503,
            "source_control_unconfigured",
            config.error ?? "GitHub App credentials are not configured.",
        );
    }
    if (config.readOnly) {
        throw new SourceControlError(
            403,
            "source_control_read_only",
            "Source Control is configured in read-only mode (FORGES_GITHUB_READ_ONLY).",
        );
    }

    const title = input.title.trim();
    if (!title) {
        throw new SourceControlError(400, "invalid_title", "Issue title is required.");
    }

    const labels = (input.labels ?? [])
        .map((label) => label.trim())
        .filter((label) => label.length > 0)
        .slice(0, 10);

    const provider =
        options?.provider ??
        (await createSourceControlProvider(config, {
            readOnly: false,
            waitUntil: options?.waitUntil,
        }));
    const repoRef = makeRepoRef(provider, config.repoOwner, config.repoName);

    try {
        const created = await provider.threads.create(repoRef, {
            kind: "issue",
            title,
            body: input.body,
            labels: labels.length > 0 ? labels : undefined,
        });
        const issueNumber = Number.parseInt(created.ref.number, 10);
        const issueUrl =
            created.url ?? `https://github.com/${config.repoFullName}/issues/${created.ref.number}`;

        await invalidateSourceControlSnapshotCache(config.repoFullName, {
            env,
            config,
            waitUntil: options?.waitUntil,
        });

        return {
            repo: config.repoFullName,
            number: Number.isFinite(issueNumber) ? issueNumber : 0,
            url: issueUrl,
            title: created.title,
            created_at: (created.createdAt ?? new Date()).toISOString(),
        };
    } catch (err) {
        if (err instanceof SourceControlError) {
            throw err;
        }
        const name = getErrorName(err);
        if (
            name === "ReadOnlyError" ||
            name === "ForbiddenError" ||
            name === "InsufficientScopeError"
        ) {
            throw new SourceControlError(
                403,
                "github_issue_forbidden",
                "GitHub App does not have permission to create issues on this repository.",
            );
        }
        console.warn("[source-control] failed to create GitHub issue", config.repoFullName, err);
        throw new SourceControlError(
            502,
            "github_issue_create_failed",
            "Failed to create GitHub issue.",
        );
    }
}
