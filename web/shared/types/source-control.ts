export type SourceControlThreadState = "open" | "closed";
export type SourceControlThreadKind = "issue" | "pull_request";
export type SourceControlCheckState = "pending" | "success" | "failure" | "neutral" | "unknown";
export type SecurityAlertKind = "dependency" | "code_scanning" | "secret" | "advisory" | "other";
export type SecurityAlertSource =
    | "github_dependabot"
    | "github_code_scanning"
    | "github_secret_scanning"
    | "github_advisory"
    | "osv";
export type SecuritySeverity = "critical" | "high" | "medium" | "low" | "unknown";
export type PackageEcosystem = "go" | "npm" | "cargo";
export type PackageUpdateKind =
    | "major"
    | "minor"
    | "patch"
    | "prerelease"
    | "up_to_date"
    | "unknown";

export interface SourceControlActor {
    login: string;
    name?: string;
    avatar_url?: string;
    url?: string;
}

export interface SourceControlLabel {
    name: string;
    color?: string;
}

export interface SourceControlReviewer {
    login: string;
    state: string;
}

export interface SourceControlChecksSummary {
    state: "pending" | "success" | "failure" | "unknown";
    total?: number;
    failed?: number;
    url?: string;
}

export interface SourceControlThreadItem {
    repo: string;
    kind: SourceControlThreadKind;
    number: number;
    title: string;
    state: string;
    is_draft: boolean;
    author?: SourceControlActor;
    labels: SourceControlLabel[];
    reviewers: SourceControlReviewer[];
    checks?: SourceControlChecksSummary;
    head_branch?: string;
    base_branch?: string;
    comment_count?: number;
    is_dependency_pr: boolean;
    url?: string;
    created_at?: string;
    updated_at?: string;
    merged_at?: string;
}

export interface SourceControlCiRunItem {
    repo: string;
    id: string;
    name: string;
    workflow?: string;
    branch?: string;
    sha?: string;
    state: SourceControlCheckState;
    event?: string;
    actor?: SourceControlActor;
    url?: string;
    started_at?: string;
    completed_at?: string;
    duration_seconds?: number;
}

export interface SourceControlSecurityAlert {
    repo?: string;
    id: string;
    advisory_ids: string[];
    source: SecurityAlertSource;
    kind: SecurityAlertKind;
    severity: SecuritySeverity;
    state: "open" | "fixed" | "dismissed" | "unknown";
    title: string;
    package_name?: string;
    ecosystem?: string;
    installed_version?: string;
    fixed_version?: string;
    url?: string;
    created_at?: string;
}

export interface SecurityScannerStatus {
    source: SecurityAlertSource;
    status: "ok" | "unavailable" | "error";
    detail?: string;
    count: number;
    incomplete?: boolean;
}

export interface SourceControlRepoInfo {
    owner: string;
    name: string;
    full_name: string;
    default_branch?: string;
    visibility?: string;
    url: string;
    open_issues_count?: number;
}

export interface SourceControlRepoSummary extends SourceControlRepoInfo {
    available: boolean;
    error?: string;
    pull_request_count: number;
    issue_count: number;
    security_alert_count: number;
    security_sources?: SecurityScannerStatus[];
    latest_ci_state?: SourceControlCheckState;
}

export interface SourceControlRateLimit {
    remaining: number;
    limit: number;
    reset_at?: string;
}

export interface SourceControlSnapshot {
    configured: boolean;
    available: boolean;
    can_write: boolean;
    fetched_at: string;
    cached: boolean;
    stale?: boolean;
    error?: string;
    missing_env?: string[];
    state: SourceControlThreadState;
    repo: SourceControlRepoInfo;
    repos: SourceControlRepoSummary[];
    rate_limit?: SourceControlRateLimit;
    pull_requests: SourceControlThreadItem[];
    issues: SourceControlThreadItem[];
    dependency_prs: SourceControlThreadItem[];
    ci_runs: SourceControlCiRunItem[];
    security_alerts: SourceControlSecurityAlert[];
    security_sources: SecurityScannerStatus[];
}

export interface PackageDependencyItem {
    repo: string;
    manifest: string;
    ecosystem: PackageEcosystem;
    name: string;
    section: "direct" | "dev";
    current_spec: string;
    current_version: string | null;
    latest_version: string | null;
    update_kind: PackageUpdateKind;
    registry_url: string;
    error?: string;
}

export interface PackageAuditSummary {
    total_direct: number;
    outdated: number;
    major: number;
    minor: number;
    patch: number;
    prerelease: number;
    up_to_date: number;
    unknown: number;
    osv_vulnerabilities: number;
}

export interface SourceControlPackagesSnapshot {
    configured: boolean;
    available: boolean;
    fetched_at: string;
    cached: boolean;
    stale?: boolean;
    error?: string;
    missing_env?: string[];
    repo: string;
    repos: string[];
    manifests_read: string[];
    summary: PackageAuditSummary;
    dependencies: PackageDependencyItem[];
    osv_alerts: SourceControlSecurityAlert[];
    osv_status: SecurityScannerStatus;
    truncated_lookups: boolean;
}

export interface FeedbackLinkedIssue {
    feedback_id: number;
    repo: string;
    issue_number: number;
    issue_url: string;
    issue_title: string;
    created_at: string;
}
