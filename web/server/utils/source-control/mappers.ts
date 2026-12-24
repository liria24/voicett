import type { SecurityAlert, Thread } from "forges";
import type {
    SecurityAlertKind,
    SecurityAlertSource,
    SecurityScannerStatus,
    SecuritySeverity,
    SourceControlCheckState,
    SourceControlCiRunItem,
    SourceControlRepoInfo,
    SourceControlSnapshot,
    SourceControlThreadItem,
} from "../../../shared/types/source-control";
import { isRecord } from "../env";

const DEPENDENCY_BOT_LOGINS = new Set([
    "dependabot[bot]",
    "dependabot",
    "renovate[bot]",
    "renovate",
    "depfu[bot]",
    "snyk-bot",
]);

const ADVISORY_ID_PATTERN =
    /\b(?:GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}|CVE-\d{4}-\d{4,}|GO-\d{4}-\d{4,}|RUSTSEC-\d{4}-\d{4})\b/gi;

export function isDependencyPrFields(params: {
    kind: "pull_request" | "issue";
    authorLogin?: string;
    authorIsBot?: boolean;
    labels: readonly { name: string }[];
    title: string;
}): boolean {
    if (params.kind !== "pull_request") {
        return false;
    }
    const login = (params.authorLogin ?? "").toLowerCase();
    if (DEPENDENCY_BOT_LOGINS.has(login)) {
        return true;
    }
    if (params.labels.some((label) => label.name.trim().toLowerCase() === "dependencies")) {
        return true;
    }
    if (
        (params.authorIsBot === true || login.endsWith("[bot]")) &&
        /^(?:build|chore)\(deps/i.test(params.title)
    ) {
        return true;
    }
    return false;
}

export function isDependencyPullRequest(thread: Thread): boolean {
    return isDependencyPrFields({
        kind: thread.kind === "pull_request" ? "pull_request" : "issue",
        authorLogin: thread.author?.login,
        authorIsBot: thread.author?.isBotHint,
        labels: thread.labels,
        title: thread.title,
    });
}

export function mapAlertKindToSource(kind: SecurityAlertKind): SecurityAlertSource {
    switch (kind) {
        case "dependency":
            return "github_dependabot";
        case "code_scanning":
            return "github_code_scanning";
        case "secret":
            return "github_secret_scanning";
        case "advisory":
            return "github_advisory";
        default:
            return "github_advisory";
    }
}

export function collectAdvisoryIdsFromString(
    input: string | undefined,
    target: Set<string>,
): void {
    if (!input) {
        return;
    }
    const matches = input.match(ADVISORY_ID_PATTERN);
    if (!matches) {
        return;
    }
    for (const match of matches) {
        target.add(match.toUpperCase());
    }
}

export function extractAdvisoryIds(alert: SecurityAlert): string[] {
    const ids = new Set<string>();
    collectAdvisoryIdsFromString(alert.title, ids);
    collectAdvisoryIdsFromString(alert.url, ids);
    if (isRecord(alert.raw)) {
        if (typeof alert.raw.ghsa_id === "string") {
            collectAdvisoryIdsFromString(alert.raw.ghsa_id, ids);
        }
        if (typeof alert.raw.cve_id === "string") {
            collectAdvisoryIdsFromString(alert.raw.cve_id, ids);
        }
        if (isRecord(alert.raw.security_advisory)) {
            const adv = alert.raw.security_advisory;
            if (typeof adv.ghsa_id === "string") {
                collectAdvisoryIdsFromString(adv.ghsa_id, ids);
            }
            if (typeof adv.cve_id === "string") {
                collectAdvisoryIdsFromString(adv.cve_id, ids);
            }
        }
    }
    return Array.from(ids);
}

export function normalizeSeverity(raw: unknown): SecuritySeverity {
    if (typeof raw !== "string") {
        return "unknown";
    }
    switch (raw.trim().toLowerCase()) {
        case "critical":
            return "critical";
        case "high":
            return "high";
        case "moderate":
        case "medium":
            return "medium";
        case "low":
            return "low";
        default:
            return "unknown";
    }
}

export function mapRollupState(raw: unknown): "pending" | "success" | "failure" | "unknown" {
    if (typeof raw !== "string") {
        return "unknown";
    }
    switch (raw.toUpperCase()) {
        case "SUCCESS":
            return "success";
        case "FAILURE":
        case "ERROR":
            return "failure";
        case "PENDING":
        case "EXPECTED":
            return "pending";
        default:
            return "unknown";
    }
}

export function mapWorkflowRunState(status: unknown, conclusion: unknown): SourceControlCheckState {
    const st = typeof status === "string" ? status.toLowerCase() : "";
    if (st === "queued" || st === "in_progress" || st === "waiting" || st === "requested") {
        return "pending";
    }
    const concl = typeof conclusion === "string" ? conclusion.toLowerCase() : "";
    switch (concl) {
        case "success":
            return "success";
        case "failure":
        case "timed_out":
        case "startup_failure":
        case "action_required":
            return "failure";
        case "cancelled":
        case "skipped":
        case "neutral":
        case "stale":
            return "neutral";
        default:
            return st === "completed" ? "neutral" : "unknown";
    }
}

export function getErrorName(err: unknown): string {
    return err instanceof Error ? err.name : "";
}

export function getErrorStatus(err: unknown): number | undefined {
    if (isRecord(err) && typeof err.status === "number") {
        return err.status;
    }
    return undefined;
}

export function isUnavailableAlertError(err: unknown): boolean {
    const name = getErrorName(err);
    const status = getErrorStatus(err);
    return (
        name === "ForbiddenError" ||
        name === "InsufficientScopeError" ||
        name === "NotFoundError" ||
        name === "UnsupportedOperationError" ||
        status === 403 ||
        status === 404
    );
}

export function sortThreadsDesc(items: SourceControlThreadItem[]): SourceControlThreadItem[] {
    return items.sort((a, b) => {
        const aMs = Date.parse(a.updated_at ?? a.created_at ?? "") || 0;
        const bMs = Date.parse(b.updated_at ?? b.created_at ?? "") || 0;
        return bMs - aMs;
    });
}

export function sortCiRunsDesc(items: SourceControlCiRunItem[]): SourceControlCiRunItem[] {
    return items.sort((a, b) => {
        const aMs = Date.parse(a.started_at ?? a.completed_at ?? "") || 0;
        const bMs = Date.parse(b.started_at ?? b.completed_at ?? "") || 0;
        return bMs - aMs;
    });
}

export function aggregateScannerStatuses(
    perRepoStatuses: readonly SecurityScannerStatus[],
): SecurityScannerStatus[] {
    const bySource = new Map<SecurityAlertSource, SecurityScannerStatus>();
    for (const st of perRepoStatuses) {
        const existing = bySource.get(st.source);
        if (!existing) {
            bySource.set(st.source, { ...st });
            continue;
        }
        existing.count += st.count;
        if (st.status === "error") {
            existing.status = "error";
            existing.detail = st.detail ?? existing.detail;
        } else if (st.status === "ok" && existing.status !== "error") {
            existing.status = "ok";
            existing.detail = undefined;
        }
    }
    return Array.from(bySource.values());
}

export function filterSourceControlSnapshot(
    snapshot: SourceControlSnapshot,
    repo?: string,
): SourceControlSnapshot {
    const repoFilter = repo?.trim().toLowerCase();
    if (!repoFilter) {
        return snapshot;
    }
    const matches = (itemRepo: string | undefined) =>
        (itemRepo ?? "").toLowerCase() === repoFilter;
    const filteredRepos = snapshot.repos.filter((r) => matches(r.full_name));
    const filteredAlerts = snapshot.security_alerts.filter((a) => matches(a.repo));

    const perRepoSources = filteredRepos.flatMap((r) => r.security_sources ?? []);
    let filteredSecuritySources: SecurityScannerStatus[];
    if (perRepoSources.length > 0) {
        filteredSecuritySources = aggregateScannerStatuses(perRepoSources);
    } else {
        const countBySource = new Map<SecurityAlertSource, number>();
        for (const alert of filteredAlerts) {
            countBySource.set(alert.source, (countBySource.get(alert.source) ?? 0) + 1);
        }
        filteredSecuritySources = snapshot.security_sources.map((src) => ({
            ...src,
            count: countBySource.get(src.source) ?? 0,
        }));
    }

    const primaryRepo: SourceControlRepoInfo = filteredRepos[0]
        ? {
              owner: filteredRepos[0].owner,
              name: filteredRepos[0].name,
              full_name: filteredRepos[0].full_name,
              default_branch: filteredRepos[0].default_branch,
              visibility: filteredRepos[0].visibility,
              url: filteredRepos[0].url,
              open_issues_count: filteredRepos[0].open_issues_count,
          }
        : snapshot.repo;

    return {
        ...snapshot,
        repo: primaryRepo,
        repos: filteredRepos,
        pull_requests: snapshot.pull_requests.filter((p) => matches(p.repo)),
        issues: snapshot.issues.filter((i) => matches(i.repo)),
        dependency_prs: snapshot.dependency_prs.filter((p) => matches(p.repo)),
        ci_runs: snapshot.ci_runs.filter((c) => matches(c.repo)),
        security_alerts: filteredAlerts,
        security_sources: filteredSecuritySources,
    };
}
