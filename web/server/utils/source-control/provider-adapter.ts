import type {
    Actor,
    ChecksSummary,
    CiRun,
    ForgeProvider,
    Page,
    RateLimit,
    SecurityAlert,
    Thread,
} from "forges";

import type {
    SecurityScannerStatus,
    SourceControlActor,
    SourceControlChecksSummary,
    SourceControlCiRunItem,
    SourceControlRateLimit,
    SourceControlRepoInfo,
    SourceControlRepoSummary,
    SourceControlSecurityAlert,
    SourceControlThreadItem,
    SourceControlThreadState,
} from "../../../shared/types/source-control";
import { sortSecurityAlertsBySeverity } from "../../../shared/utils/security-alerts";
import { SOURCE_CONTROL_CACHE_TTL_MS, SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS } from "./config";
import type { RepoSlug } from "./config";
import { makeRepoRef } from "./github-auth";
import {
    extractAdvisoryIds,
    isDependencyPullRequest,
    isUnavailableAlertError,
    mapAlertKindToSource,
} from "./mappers";
import { commonRepoCacheKey, readCommonRepoCache, writeCommonRepoCache } from "./repo-cache";
import type { CommonRepoSlice } from "./repo-cache";

const SECURITY_ALERT_KINDS = ["dependency", "code_scanning", "secret", "advisory"] as const;
type GitHubAlertKind = (typeof SECURITY_ALERT_KINDS)[number];

function toIsoString(date: Date | undefined): string | undefined {
    if (!date) {
        return undefined;
    }
    const ms = date.getTime();
    return Number.isFinite(ms) ? date.toISOString() : undefined;
}

function mapActor(actor: Actor | undefined): SourceControlActor | undefined {
    if (!actor) {
        return undefined;
    }
    return {
        login: actor.login,
        name: actor.name,
        avatar_url: actor.avatarUrl,
        url: actor.url,
    };
}

function mapChecks(checks: ChecksSummary | undefined): SourceControlChecksSummary | undefined {
    if (!checks) {
        return undefined;
    }
    return {
        state: checks.state,
        total: checks.total,
        failed: checks.failed,
        url: checks.url,
    };
}

function mapThread(thread: Thread, repoFullName: string): SourceControlThreadItem {
    const parsedNum = Number.parseInt(thread.ref.number, 10);
    return {
        repo: repoFullName,
        kind: thread.kind === "pull_request" ? "pull_request" : "issue",
        number: Number.isFinite(parsedNum) ? parsedNum : 0,
        title: thread.title,
        state: thread.state,
        is_draft: thread.isDraft,
        author: mapActor(thread.author),
        labels: thread.labels.map((label) => ({
            name: label.name,
            color: label.colour,
        })),
        reviewers: thread.reviewers.map((reviewer) => ({
            login: reviewer.actor.login,
            state: reviewer.state,
        })),
        checks: mapChecks(thread.checks),
        head_branch: thread.branches?.head.ref,
        base_branch: thread.branches?.base.ref,
        comment_count: thread.commentCount,
        is_dependency_pr: isDependencyPullRequest(thread),
        url: thread.url,
        created_at: toIsoString(thread.createdAt),
        updated_at: toIsoString(thread.updatedAt),
        merged_at: toIsoString(thread.mergedAt),
    };
}

function mapCiRun(run: CiRun, repoFullName: string): SourceControlCiRunItem {
    const startedMs = run.startedAt?.getTime() ?? run.createdAt?.getTime();
    const completedMs = run.completedAt?.getTime();
    const durationSeconds =
        startedMs !== undefined && completedMs !== undefined && completedMs >= startedMs
            ? Math.round((completedMs - startedMs) / 1000)
            : undefined;
    return {
        repo: repoFullName,
        id: `${repoFullName}:${run.ref.id}`,
        name: run.name,
        branch: run.branch,
        sha: run.sha,
        state: run.state,
        event: run.eventRaw,
        actor: mapActor(run.actor),
        url: run.url,
        started_at: toIsoString(run.startedAt ?? run.createdAt),
        completed_at: toIsoString(run.completedAt),
        duration_seconds: durationSeconds,
    };
}

function mapSecurityAlert(alert: SecurityAlert, repoFullName: string): SourceControlSecurityAlert {
    const source = mapAlertKindToSource(alert.kind);
    return {
        repo: repoFullName,
        id: `${repoFullName}:${source}:${alert.ref.id}`,
        advisory_ids: extractAdvisoryIds(alert),
        source,
        kind: alert.kind,
        severity: alert.severity,
        state: alert.state,
        title: alert.title,
        package_name: alert.package?.name,
        ecosystem: alert.package?.ecosystem,
        installed_version: alert.package?.vulnerableRange,
        fixed_version: alert.package?.fixedIn,
        url: alert.url,
        created_at: toIsoString(alert.createdAt),
    };
}

function mapRateLimit(rl: RateLimit | undefined): SourceControlRateLimit | undefined {
    if (!rl || typeof rl.remaining !== "number" || typeof rl.limit !== "number") {
        return undefined;
    }
    return {
        remaining: rl.remaining,
        limit: rl.limit,
        reset_at: toIsoString(rl.resetAt),
    };
}

function pickLatestRateLimit(
    pages: ReadonlyArray<Page<unknown> | null>,
): SourceControlRateLimit | undefined {
    for (const page of pages) {
        const mapped = mapRateLimit(page?.rateLimit);
        if (mapped) {
            return mapped;
        }
    }
    return undefined;
}

/**
 * Isolated `forges` read adapter used solely when an explicit `ForgeProvider` (such as
 * `forges/fake` in tests) is injected. Production reads use the batched GraphQL + REST path.
 */
export async function fetchSingleRepoViaProvider(
    provider: ForgeProvider,
    repo: RepoSlug,
    state: SourceControlThreadState,
    fetchedAt: string,
    nowMs: number,
    refresh: boolean,
    appId?: number,
): Promise<{
    summary: SourceControlRepoSummary;
    pullRequests: SourceControlThreadItem[];
    issues: SourceControlThreadItem[];
    ciRuns: SourceControlCiRunItem[];
    securityAlerts: SourceControlSecurityAlert[];
    securitySources: SecurityScannerStatus[];
    rateLimit?: SourceControlRateLimit;
    error?: string;
}> {
    const repoRef = makeRepoRef(provider, repo.owner, repo.name);
    const baseRepo: SourceControlRepoInfo = {
        owner: repo.owner,
        name: repo.name,
        full_name: repo.fullName,
        url: `https://github.com/${repo.fullName}`,
    };

    const commonKey = commonRepoCacheKey(appId, repo.fullName);
    const cachedCommon = refresh ? null : await readCommonRepoCache(commonKey, null, nowMs);
    const prPromise = provider.threads
        .list(repoRef, {
            kind: "pull_request",
            state,
            perPage: 30,
            sort: "updated",
            direction: "desc",
        })
        .page();
    const issuePromise = provider.threads
        .list(repoRef, {
            kind: "issue",
            state,
            perPage: 30,
            sort: "updated",
            direction: "desc",
        })
        .page();

    let commonSlice: CommonRepoSlice;
    let prRes: PromiseSettledResult<Page<Thread>>;
    let issueRes: PromiseSettledResult<Page<Thread>>;

    if (cachedCommon) {
        [prRes, issueRes] = await Promise.allSettled([prPromise, issuePromise]);
        commonSlice = cachedCommon;
    } else {
        const [settledPr, settledIssue, repoRes, ciRes, ...alertResults] = await Promise.allSettled(
            [
                prPromise,
                issuePromise,
                provider.repos.get(repoRef),
                provider.ci.runs(repoRef, { perPage: 15 }).page(),
                ...SECURITY_ALERT_KINDS.map((kind) =>
                    provider.securityAlerts
                        .list(repoRef, { kind, state: "open", perPage: 30 })
                        .page(),
                ),
            ],
        );
        prRes = settledPr;
        issueRes = settledIssue;

        const commonErrors: string[] = [];
        let repoInfo: SourceControlRepoInfo = baseRepo;
        let repoOk = false;

        if (repoRes.status === "fulfilled") {
            repoOk = true;
            const r = repoRes.value;
            repoInfo = {
                owner: r.ref.owner,
                name: r.ref.name,
                full_name: `${r.ref.owner}/${r.ref.name}`,
                default_branch: r.defaultBranch,
                visibility: r.visibility,
                url: r.url ?? baseRepo.url,
                open_issues_count: r.openIssueCount,
            };
        } else {
            console.warn(
                "[source-control] provider failed to load repository",
                repo.fullName,
                repoRes.reason,
            );
            commonErrors.push("repo: failed to load repository");
        }

        let ciRateLimit: SourceControlRateLimit | undefined;
        let ciOk = false;
        const ciRuns: SourceControlCiRunItem[] = [];
        if (ciRes.status === "fulfilled") {
            ciOk = true;
            ciRateLimit = mapRateLimit(ciRes.value.rateLimit);
            for (const run of ciRes.value.items) {
                ciRuns.push(mapCiRun(run, repoInfo.full_name));
            }
        } else if (!isUnavailableAlertError(ciRes.reason)) {
            console.warn(
                "[source-control] provider failed to load CI runs",
                repo.fullName,
                ciRes.reason,
            );
            commonErrors.push("ci: failed to load CI runs");
        }

        const securityAlerts: SourceControlSecurityAlert[] = [];
        const securitySources: SecurityScannerStatus[] = [];

        for (let i = 0; i < SECURITY_ALERT_KINDS.length; i++) {
            const kind: GitHubAlertKind = SECURITY_ALERT_KINDS[i]!;
            const source = mapAlertKindToSource(kind);
            const settled = alertResults[i];
            if (!settled) {
                continue;
            }
            if (settled.status === "fulfilled") {
                const mapped = settled.value.items.map((a) =>
                    mapSecurityAlert(a, repoInfo.full_name),
                );
                securityAlerts.push(...mapped);
                securitySources.push({
                    source,
                    status: "ok",
                    count: mapped.length,
                });
            } else if (isUnavailableAlertError(settled.reason)) {
                securitySources.push({
                    source,
                    status: "unavailable",
                    detail: "Not enabled or app permission not granted",
                    count: 0,
                });
            } else {
                console.warn(
                    "[source-control] provider failed to query security alerts",
                    repo.fullName,
                    kind,
                    settled.reason,
                );
                securitySources.push({
                    source,
                    status: "error",
                    detail: "failed to query alerts",
                    count: 0,
                });
            }
        }

        commonSlice = {
            fetched_at: fetchedAt,
            repo: repoInfo,
            repo_ok: repoOk,
            ci_runs: ciRuns,
            ci_ok: ciOk,
            ci_rate_limit: ciRateLimit,
            security_alerts: sortSecurityAlertsBySeverity(securityAlerts),
            security_sources: securitySources,
            errors: commonErrors,
        };

        if (repoOk || ciOk || securityAlerts.length > 0) {
            const hasCommonErrors =
                commonErrors.length > 0 || securitySources.some((s) => s.status === "error");
            writeCommonRepoCache(
                commonKey,
                commonSlice,
                hasCommonErrors
                    ? SOURCE_CONTROL_DEGRADED_CACHE_TTL_MS
                    : SOURCE_CONTROL_CACHE_TTL_MS,
                null,
                nowMs,
            );
        }
    }

    const errors: string[] = [...commonSlice.errors];
    let successCount = (commonSlice.repo_ok ? 1 : 0) + (commonSlice.ci_ok ? 1 : 0);

    let prPage: Page<Thread> | null = null;
    const pullRequests: SourceControlThreadItem[] = [];
    if (prRes.status === "fulfilled") {
        successCount++;
        prPage = prRes.value;
        for (const item of prRes.value.items) {
            pullRequests.push(mapThread(item, commonSlice.repo.full_name));
        }
    } else {
        console.warn(
            "[source-control] provider failed to load pull requests",
            repo.fullName,
            prRes.reason,
        );
        errors.push("pulls: failed to load pull requests");
    }

    let issuePage: Page<Thread> | null = null;
    const issues: SourceControlThreadItem[] = [];
    if (issueRes.status === "fulfilled") {
        successCount++;
        issuePage = issueRes.value;
        for (const item of issueRes.value.items) {
            if (item.kind === "issue") {
                issues.push(mapThread(item, commonSlice.repo.full_name));
            }
        }
    } else {
        console.warn(
            "[source-control] provider failed to load issues",
            repo.fullName,
            issueRes.reason,
        );
        errors.push("issues: failed to load issues");
    }

    // Align `open_issues_count` semantics with GraphQL (`issues(states: [OPEN]) { totalCount }`),
    // which counts open issues only and excludes pull requests.
    let alignedOpenIssuesCount = commonSlice.repo.open_issues_count;
    if (state === "open" && issuePage) {
        if (typeof issuePage.total === "number") {
            alignedOpenIssuesCount = issuePage.total;
        } else if (!issuePage.cursor) {
            alignedOpenIssuesCount = issues.length;
        } else if (typeof alignedOpenIssuesCount === "number" && prPage) {
            const openPrCount =
                typeof prPage.total === "number" ? prPage.total : pullRequests.length;
            alignedOpenIssuesCount = Math.max(issues.length, alignedOpenIssuesCount - openPrCount);
        }
        commonSlice.repo.open_issues_count = alignedOpenIssuesCount;
    }

    const available = successCount > 0;
    const summary: SourceControlRepoSummary = {
        ...commonSlice.repo,
        open_issues_count: alignedOpenIssuesCount,
        available,
        error: errors.length > 0 ? errors.join(" · ") : undefined,
        pull_request_count: pullRequests.length,
        issue_count: issues.length,
        security_alert_count: commonSlice.security_alerts.length,
        security_sources: commonSlice.security_sources,
        latest_ci_state: commonSlice.ci_runs[0]?.state,
    };

    return {
        summary,
        pullRequests,
        issues,
        ciRuns: commonSlice.ci_runs,
        securityAlerts: commonSlice.security_alerts,
        securitySources: commonSlice.security_sources,
        rateLimit: pickLatestRateLimit([prPage, issuePage]) ?? commonSlice.ci_rate_limit,
        error: summary.error,
    };
}
