import type { FetchLike as ForgeFetchLike } from "forges";

import type {
    SecurityScannerStatus,
    SourceControlActor,
    SourceControlChecksSummary,
    SourceControlRateLimit,
    SourceControlRepoInfo,
    SourceControlSecurityAlert,
    SourceControlThreadItem,
    SourceControlThreadState,
} from "../../../shared/types/source-control";
import { isRecord } from "../env";
import { escapeGraphqlString, fetchJsonWithTimeout } from "../http-client";
import { SOURCE_CONTROL_TIMEOUT_MS } from "./config";
import type { RepoSlug } from "./config";
import { isDependencyPrFields, mapRollupState, normalizeSeverity } from "./mappers";

export interface GraphQLBatchResult {
    repos: Map<
        string,
        {
            info: SourceControlRepoInfo;
            pullRequests: SourceControlThreadItem[];
            issues: SourceControlThreadItem[];
            dependabotAlerts: SourceControlSecurityAlert[];
            dependabotStatus: SecurityScannerStatus;
            error?: string;
        }
    >;
    rateLimit?: SourceControlRateLimit;
    fatalError?: string;
}

function buildOwnerGraphQLQuery(
    repos: readonly RepoSlug[],
    state: SourceControlThreadState,
    includeDependabot: boolean,
): string {
    const prStates = state === "closed" ? "[CLOSED, MERGED]" : "[OPEN]";
    const issueStates = state === "closed" ? "[CLOSED]" : "[OPEN]";
    const vulnBlock = includeDependabot
        ? `
    vulnerabilityAlerts(first: 30, states: [OPEN]) {
      nodes {
        id
        number
        createdAt
        securityVulnerability {
          severity
          vulnerableVersionRange
          firstPatchedVersion { identifier }
          package { name ecosystem }
          advisory {
            ghsaId
            summary
            permalink
            identifiers { type value }
          }
        }
      }
    }`
        : "";

    const repoBlocks = repos
        .map(
            (repo, idx) => `
  r${idx}: repository(owner: "${escapeGraphqlString(repo.owner)}", name: "${escapeGraphqlString(repo.name)}") {
    nameWithOwner
    url
    visibility
    defaultBranchRef { name }
    openIssues: issues(states: [OPEN]) { totalCount }
    pullRequests(first: 25, states: ${prStates}, orderBy: { field: UPDATED_AT, direction: DESC }) {
      nodes {
        number
        title
        state
        isDraft
        url
        createdAt
        updatedAt
        mergedAt
        headRefName
        baseRefName
        author { login avatarUrl url }
        comments { totalCount }
        labels(first: 8) { nodes { name color } }
        reviews(last: 6) { nodes { state author { login } } }
        commits(last: 1) {
          nodes {
            commit {
              statusCheckRollup {
                state
                contexts(first: 1) { totalCount }
              }
            }
          }
        }
      }
    }
    issues(first: 25, states: ${issueStates}, orderBy: { field: UPDATED_AT, direction: DESC }) {
      nodes {
        number
        title
        state
        url
        createdAt
        updatedAt
        author { login avatarUrl url }
        comments { totalCount }
        labels(first: 8) { nodes { name color } }
      }
    }${vulnBlock}
  }`,
        )
        .join("\n");

    return `query SourceControlBatch {
  rateLimit { remaining limit resetAt }${repoBlocks}
}`;
}

function parseGraphqlActor(raw: unknown): SourceControlActor | undefined {
    if (!isRecord(raw) || typeof raw.login !== "string") {
        return undefined;
    }
    return {
        login: raw.login,
        avatar_url: typeof raw.avatarUrl === "string" ? raw.avatarUrl : undefined,
        url: typeof raw.url === "string" ? raw.url : undefined,
    };
}

function parseGraphqlLabels(raw: unknown): Array<{ name: string; color?: string }> {
    if (!isRecord(raw) || !Array.isArray(raw.nodes)) {
        return [];
    }
    const out: Array<{ name: string; color?: string }> = [];
    for (const item of raw.nodes) {
        if (isRecord(item) && typeof item.name === "string") {
            out.push({
                name: item.name,
                color: typeof item.color === "string" ? item.color : undefined,
            });
        }
    }
    return out;
}

function parseGraphqlPr(raw: unknown, repoFullName: string): SourceControlThreadItem | null {
    if (!isRecord(raw) || typeof raw.number !== "number" || typeof raw.title !== "string") {
        return null;
    }
    const author = parseGraphqlActor(raw.author);
    const labels = parseGraphqlLabels(raw.labels);
    const stateRaw = typeof raw.state === "string" ? raw.state.toLowerCase() : "open";
    const state = stateRaw === "merged" ? "merged" : stateRaw === "closed" ? "closed" : "open";

    const latestByReviewer = new Map<string, { login: string; state: string }>();
    if (isRecord(raw.reviews) && Array.isArray(raw.reviews.nodes)) {
        for (const rev of raw.reviews.nodes) {
            if (!isRecord(rev) || !isRecord(rev.author) || typeof rev.author.login !== "string") {
                continue;
            }
            const reviewerKey = rev.author.login.toLowerCase();
            latestByReviewer.delete(reviewerKey);
            latestByReviewer.set(reviewerKey, {
                login: rev.author.login,
                state: typeof rev.state === "string" ? rev.state.toLowerCase() : "commented",
            });
        }
    }
    const reviewers = Array.from(latestByReviewer.values());

    let checks: SourceControlChecksSummary | undefined;
    if (isRecord(raw.commits) && Array.isArray(raw.commits.nodes)) {
        const lastCommitNode: unknown = raw.commits.nodes[0];
        if (isRecord(lastCommitNode) && isRecord(lastCommitNode.commit)) {
            const rollup = lastCommitNode.commit.statusCheckRollup;
            if (isRecord(rollup)) {
                const total =
                    isRecord(rollup.contexts) && typeof rollup.contexts.totalCount === "number"
                        ? rollup.contexts.totalCount
                        : undefined;
                checks = {
                    state: mapRollupState(rollup.state),
                    total,
                };
            }
        }
    }

    const commentCount =
        isRecord(raw.comments) && typeof raw.comments.totalCount === "number"
            ? raw.comments.totalCount
            : undefined;

    return {
        repo: repoFullName,
        kind: "pull_request",
        number: raw.number,
        title: raw.title,
        state,
        is_draft: raw.isDraft === true,
        author,
        labels,
        reviewers,
        checks,
        head_branch: typeof raw.headRefName === "string" ? raw.headRefName : undefined,
        base_branch: typeof raw.baseRefName === "string" ? raw.baseRefName : undefined,
        comment_count: commentCount,
        is_dependency_pr: isDependencyPrFields({
            kind: "pull_request",
            authorLogin: author?.login,
            labels,
            title: raw.title,
        }),
        url: typeof raw.url === "string" ? raw.url : undefined,
        created_at: typeof raw.createdAt === "string" ? raw.createdAt : undefined,
        updated_at: typeof raw.updatedAt === "string" ? raw.updatedAt : undefined,
        merged_at: typeof raw.mergedAt === "string" ? raw.mergedAt : undefined,
    };
}

function parseGraphqlIssue(raw: unknown, repoFullName: string): SourceControlThreadItem | null {
    if (!isRecord(raw) || typeof raw.number !== "number" || typeof raw.title !== "string") {
        return null;
    }
    const author = parseGraphqlActor(raw.author);
    const labels = parseGraphqlLabels(raw.labels);
    const stateRaw = typeof raw.state === "string" ? raw.state.toLowerCase() : "open";
    const commentCount =
        isRecord(raw.comments) && typeof raw.comments.totalCount === "number"
            ? raw.comments.totalCount
            : undefined;

    return {
        repo: repoFullName,
        kind: "issue",
        number: raw.number,
        title: raw.title,
        state: stateRaw === "closed" ? "closed" : "open",
        is_draft: false,
        author,
        labels,
        reviewers: [],
        comment_count: commentCount,
        is_dependency_pr: false,
        url: typeof raw.url === "string" ? raw.url : undefined,
        created_at: typeof raw.createdAt === "string" ? raw.createdAt : undefined,
        updated_at: typeof raw.updatedAt === "string" ? raw.updatedAt : undefined,
    };
}

function parseGraphqlVulnerabilityAlert(
    raw: unknown,
    repoFullName: string,
): SourceControlSecurityAlert | null {
    if (!isRecord(raw)) {
        return null;
    }
    const vuln = isRecord(raw.securityVulnerability) ? raw.securityVulnerability : null;
    if (!vuln) {
        return null;
    }
    const pkg = isRecord(vuln.package) ? vuln.package : null;
    const adv = isRecord(vuln.advisory) ? vuln.advisory : null;

    const advisoryIds = new Set<string>();
    if (adv && typeof adv.ghsaId === "string") {
        advisoryIds.add(adv.ghsaId.toUpperCase());
    }
    if (adv && Array.isArray(adv.identifiers)) {
        for (const ident of adv.identifiers) {
            if (isRecord(ident) && typeof ident.value === "string") {
                advisoryIds.add(ident.value.toUpperCase());
            }
        }
    }

    const alertNum = typeof raw.number === "number" ? String(raw.number) : String(raw.id ?? "");
    const pkgName = pkg && typeof pkg.name === "string" ? pkg.name : undefined;
    const ecosystem =
        pkg && typeof pkg.ecosystem === "string" ? pkg.ecosystem.toLowerCase() : undefined;
    const title =
        adv && typeof adv.summary === "string" && adv.summary.trim().length > 0
            ? adv.summary.trim()
            : pkgName
              ? `Vulnerability in ${pkgName}`
              : "Dependabot security alert";
    const fixedVersion =
        isRecord(vuln.firstPatchedVersion) &&
        typeof vuln.firstPatchedVersion.identifier === "string"
            ? vuln.firstPatchedVersion.identifier
            : undefined;
    const url =
        typeof raw.number === "number"
            ? `https://github.com/${repoFullName}/security/dependabot/${raw.number}`
            : adv && typeof adv.permalink === "string"
              ? adv.permalink
              : undefined;

    return {
        repo: repoFullName,
        id: `${repoFullName}:github_dependabot:${alertNum}`,
        advisory_ids: Array.from(advisoryIds),
        source: "github_dependabot",
        kind: "dependency",
        severity: normalizeSeverity(vuln.severity),
        state: "open",
        title,
        package_name: pkgName,
        ecosystem,
        installed_version:
            typeof vuln.vulnerableVersionRange === "string"
                ? vuln.vulnerableVersionRange
                : undefined,
        fixed_version: fixedVersion,
        url,
        created_at: typeof raw.createdAt === "string" ? raw.createdAt : undefined,
    };
}

function isGraphqlPermissionOrUnavailableError(errItem: Record<string, unknown>): boolean {
    if (typeof errItem.type === "string") {
        const errType = errItem.type.trim().toUpperCase();
        if (
            errType === "FORBIDDEN" ||
            errType === "INSUFFICIENT_SCOPES" ||
            errType === "NOT_FOUND"
        ) {
            return true;
        }
        return false;
    }
    const msg = typeof errItem.message === "string" ? errItem.message : "";
    if (/\b(?:rate limit|secondary rate|timeout|something went wrong|internal)\b/i.test(msg)) {
        return false;
    }
    return /\b(?:forbidden|permission|not enabled|disabled|resource not accessible|insufficient)\b/i.test(
        msg,
    );
}

export async function fetchOwnerReposViaGraphQL(
    repos: readonly RepoSlug[],
    state: SourceControlThreadState,
    includeDependabot: boolean,
    token: string,
    fetchImpl: ForgeFetchLike,
): Promise<GraphQLBatchResult> {
    const query = buildOwnerGraphQLQuery(repos, state, includeDependabot);
    const out: GraphQLBatchResult = { repos: new Map() };

    let res: { ok: boolean; status: number; headers: Headers; data: unknown };
    try {
        res = await fetchJsonWithTimeout(
            fetchImpl,
            "https://api.github.com/graphql",
            {
                method: "POST",
                headers: {
                    Accept: "application/vnd.github+json",
                    Authorization: `Bearer ${token}`,
                    "Content-Type": "application/json",
                },
                body: JSON.stringify({ query }),
            },
            SOURCE_CONTROL_TIMEOUT_MS,
        );
    } catch (err) {
        console.warn("[source-control] GitHub GraphQL request failed", err);
        out.fatalError = "GitHub GraphQL request failed";
        return out;
    }

    if (!res.ok) {
        console.warn("[source-control] GitHub GraphQL HTTP error", res.status);
        out.fatalError = `GitHub GraphQL HTTP ${res.status}`;
        return out;
    }

    const body = res.data;
    if (!isRecord(body)) {
        out.fatalError = "GitHub GraphQL returned invalid response";
        return out;
    }

    const errorsByAlias = new Map<
        string,
        { repoErr?: string; vulnForbidden?: boolean; vulnError?: boolean }
    >();
    if (Array.isArray(body.errors) && body.errors.length > 0) {
        console.warn("[source-control] GitHub GraphQL partial errors", body.errors);
        for (const errItem of body.errors) {
            if (!isRecord(errItem)) {
                continue;
            }
            const path = Array.isArray(errItem.path) ? errItem.path : [];
            const alias = typeof path[0] === "string" ? path[0] : "";
            if (!alias) {
                if (!out.fatalError) {
                    out.fatalError = "GitHub GraphQL returned an error";
                }
                continue;
            }
            const entry = errorsByAlias.get(alias) ?? {};
            if (path.includes("vulnerabilityAlerts")) {
                if (isGraphqlPermissionOrUnavailableError(errItem)) {
                    entry.vulnForbidden = true;
                } else {
                    entry.vulnError = true;
                }
            } else {
                entry.repoErr = isGraphqlPermissionOrUnavailableError(errItem)
                    ? "Repository not accessible"
                    : "GitHub GraphQL query error";
            }
            errorsByAlias.set(alias, entry);
        }
    }

    const data = isRecord(body.data) ? body.data : null;
    if (data && isRecord(data.rateLimit)) {
        const rl = data.rateLimit;
        if (typeof rl.remaining === "number" && typeof rl.limit === "number") {
            out.rateLimit = {
                remaining: rl.remaining,
                limit: rl.limit,
                reset_at: typeof rl.resetAt === "string" ? rl.resetAt : undefined,
            };
        }
    }

    for (let i = 0; i < repos.length; i++) {
        const repo = repos[i]!;
        const alias = `r${i}`;
        const aliasErr = errorsByAlias.get(alias);
        const rawRepo = data && isRecord(data[alias]) ? data[alias] : null;
        if (!rawRepo) {
            out.repos.set(repo.fullName, {
                info: {
                    owner: repo.owner,
                    name: repo.name,
                    full_name: repo.fullName,
                    url: `https://github.com/${repo.fullName}`,
                },
                pullRequests: [],
                issues: [],
                dependabotAlerts: [],
                dependabotStatus: {
                    source: "github_dependabot",
                    status: "unavailable",
                    detail: aliasErr?.repoErr ?? "Repository not accessible",
                    count: 0,
                },
                error: aliasErr?.repoErr ?? "Repository not accessible",
            });
            continue;
        }

        const info: SourceControlRepoInfo = {
            owner: repo.owner,
            name: repo.name,
            full_name:
                typeof rawRepo.nameWithOwner === "string" ? rawRepo.nameWithOwner : repo.fullName,
            default_branch:
                isRecord(rawRepo.defaultBranchRef) &&
                typeof rawRepo.defaultBranchRef.name === "string"
                    ? rawRepo.defaultBranchRef.name
                    : undefined,
            visibility:
                typeof rawRepo.visibility === "string"
                    ? rawRepo.visibility.toLowerCase()
                    : undefined,
            url:
                typeof rawRepo.url === "string"
                    ? rawRepo.url
                    : `https://github.com/${repo.fullName}`,
            open_issues_count:
                isRecord(rawRepo.openIssues) && typeof rawRepo.openIssues.totalCount === "number"
                    ? rawRepo.openIssues.totalCount
                    : undefined,
        };

        const pullRequests: SourceControlThreadItem[] = [];
        if (isRecord(rawRepo.pullRequests) && Array.isArray(rawRepo.pullRequests.nodes)) {
            for (const node of rawRepo.pullRequests.nodes) {
                const mapped = parseGraphqlPr(node, info.full_name);
                if (mapped) {
                    pullRequests.push(mapped);
                }
            }
        }

        const issues: SourceControlThreadItem[] = [];
        if (isRecord(rawRepo.issues) && Array.isArray(rawRepo.issues.nodes)) {
            for (const node of rawRepo.issues.nodes) {
                const mapped = parseGraphqlIssue(node, info.full_name);
                if (mapped) {
                    issues.push(mapped);
                }
            }
        }

        const dependabotAlerts: SourceControlSecurityAlert[] = [];
        let dependabotStatus: SecurityScannerStatus;
        if (!includeDependabot) {
            dependabotStatus = { source: "github_dependabot", status: "ok", count: 0 };
        } else if (aliasErr?.vulnError) {
            dependabotStatus = {
                source: "github_dependabot",
                status: "error",
                detail: "Failed to load Dependabot alerts",
                count: 0,
            };
        } else if (aliasErr?.vulnForbidden) {
            dependabotStatus = {
                source: "github_dependabot",
                status: "unavailable",
                detail: "Not enabled or app permission not granted",
                count: 0,
            };
        } else if (
            isRecord(rawRepo.vulnerabilityAlerts) &&
            Array.isArray(rawRepo.vulnerabilityAlerts.nodes)
        ) {
            for (const node of rawRepo.vulnerabilityAlerts.nodes) {
                const mapped = parseGraphqlVulnerabilityAlert(node, info.full_name);
                if (mapped) {
                    dependabotAlerts.push(mapped);
                }
            }
            dependabotStatus = {
                source: "github_dependabot",
                status: "ok",
                count: dependabotAlerts.length,
            };
        } else {
            dependabotStatus = {
                source: "github_dependabot",
                status: "unavailable",
                detail: "Dependabot alerts unavailable",
                count: 0,
            };
        }

        out.repos.set(repo.fullName, {
            info,
            pullRequests,
            issues,
            dependabotAlerts,
            dependabotStatus,
            error: aliasErr?.repoErr,
        });
    }

    return out;
}
