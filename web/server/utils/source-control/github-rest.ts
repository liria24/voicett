import type { FetchLike as ForgeFetchLike } from "forges";
import type {
    SecurityAlertSource,
    SecurityScannerStatus,
    SourceControlActor,
    SourceControlCiRunItem,
    SourceControlSecurityAlert,
} from "../../../shared/types/source-control";
import { isRecord } from "../env";
import { fetchJsonWithTimeout } from "../http-client";
import { type RepoSlug, SOURCE_CONTROL_TIMEOUT_MS } from "./config";
import {
    collectAdvisoryIdsFromString,
    mapWorkflowRunState,
    normalizeSeverity,
} from "./mappers";
import { isScannerCachedUnavailable, markScannerUnavailable } from "./repo-cache";

export async function fetchRepoActionsRunsRest(
    repo: RepoSlug,
    token: string,
    fetchImpl: ForgeFetchLike,
): Promise<{ runs: SourceControlCiRunItem[]; ok: boolean; error?: string }> {
    try {
        const res = await fetchJsonWithTimeout(
            fetchImpl,
            `https://api.github.com/repos/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}/actions/runs?per_page=10`,
            {
                method: "GET",
                headers: {
                    Accept: "application/vnd.github+json",
                    Authorization: `Bearer ${token}`,
                    "X-GitHub-Api-Version": "2022-11-28",
                },
            },
            SOURCE_CONTROL_TIMEOUT_MS,
        );
        if (res.status === 403 || res.status === 404) {
            return { runs: [], ok: false };
        }
        if (!res.ok) {
            return { runs: [], ok: false, error: `actions HTTP ${res.status}` };
        }
        const raw = res.data;
        if (!isRecord(raw) || !Array.isArray(raw.workflow_runs)) {
            return { runs: [], ok: true };
        }
        const runs: SourceControlCiRunItem[] = [];
        for (const item of raw.workflow_runs) {
            if (!isRecord(item)) {
                continue;
            }
            const startedAt =
                typeof item.run_started_at === "string"
                    ? item.run_started_at
                    : typeof item.created_at === "string"
                      ? item.created_at
                      : undefined;
            const updatedAt = typeof item.updated_at === "string" ? item.updated_at : undefined;
            const startedMs = startedAt ? Date.parse(startedAt) : Number.NaN;
            const completedMs =
                item.status === "completed" && updatedAt ? Date.parse(updatedAt) : Number.NaN;
            const durationSeconds =
                Number.isFinite(startedMs) &&
                Number.isFinite(completedMs) &&
                completedMs >= startedMs
                    ? Math.round((completedMs - startedMs) / 1000)
                    : undefined;

            const actorRaw = isRecord(item.triggering_actor)
                ? item.triggering_actor
                : isRecord(item.actor)
                  ? item.actor
                  : null;
            const actor: SourceControlActor | undefined =
                actorRaw && typeof actorRaw.login === "string"
                    ? {
                          login: actorRaw.login,
                          avatar_url:
                              typeof actorRaw.avatar_url === "string"
                                  ? actorRaw.avatar_url
                                  : undefined,
                          url:
                              typeof actorRaw.html_url === "string"
                                  ? actorRaw.html_url
                                  : undefined,
                      }
                    : undefined;

            runs.push({
                repo: repo.fullName,
                id: `${repo.fullName}:${String(item.id ?? "")}`,
                name:
                    typeof item.name === "string" && item.name.trim().length > 0
                        ? item.name
                        : "Workflow",
                branch: typeof item.head_branch === "string" ? item.head_branch : undefined,
                sha: typeof item.head_sha === "string" ? item.head_sha : undefined,
                state: mapWorkflowRunState(item.status, item.conclusion),
                event: typeof item.event === "string" ? item.event : undefined,
                actor,
                url: typeof item.html_url === "string" ? item.html_url : undefined,
                started_at: startedAt,
                completed_at: item.status === "completed" ? updatedAt : undefined,
                duration_seconds: durationSeconds,
            });
        }
        return { runs, ok: true };
    } catch (err) {
        console.warn("[source-control] failed to load CI runs", repo.fullName, err);
        return { runs: [], ok: false, error: "failed to load CI runs" };
    }
}

export async function fetchRepoRestSecurityAlerts(
    repo: RepoSlug,
    kind: "code_scanning" | "secret",
    token: string,
    fetchImpl: ForgeFetchLike,
    edgeCache: Cache | null,
    nowMs: number,
    waitUntilFn?: (promise: Promise<unknown>) => void,
): Promise<{ alerts: SourceControlSecurityAlert[]; status: SecurityScannerStatus }> {
    const source: SecurityAlertSource =
        kind === "code_scanning" ? "github_code_scanning" : "github_secret_scanning";

    if (await isScannerCachedUnavailable(repo.fullName, kind, edgeCache, nowMs)) {
        return {
            alerts: [],
            status: {
                source,
                status: "unavailable",
                detail: "Not enabled or app permission not granted",
                count: 0,
            },
        };
    }

    const endpoint =
        kind === "code_scanning"
            ? `https://api.github.com/repos/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}/code-scanning/alerts?state=open&per_page=30`
            : `https://api.github.com/repos/${encodeURIComponent(repo.owner)}/${encodeURIComponent(repo.name)}/secret-scanning/alerts?state=open&per_page=30`;

    try {
        const res = await fetchJsonWithTimeout(
            fetchImpl,
            endpoint,
            {
                method: "GET",
                headers: {
                    Accept: "application/vnd.github+json",
                    Authorization: `Bearer ${token}`,
                    "X-GitHub-Api-Version": "2022-11-28",
                },
            },
            SOURCE_CONTROL_TIMEOUT_MS,
        );
        const rateLimitRemaining = res.headers.get("x-ratelimit-remaining");
        const retryAfter = res.headers.get("retry-after");
        const isRateLimited403 =
            res.status === 403 &&
            (rateLimitRemaining === "0" || (retryAfter !== null && retryAfter.trim().length > 0));
        if (isRateLimited403 || res.status === 429) {
            console.warn("[source-control] GitHub security alerts rate limited", {
                repo: repo.fullName,
                kind,
                status: res.status,
                rateLimitRemaining,
                retryAfter,
            });
            return {
                alerts: [],
                status: {
                    source,
                    status: "error",
                    detail: "GitHub API rate limit exceeded",
                    count: 0,
                },
            };
        }
        if (res.status === 403 || res.status === 404) {
            markScannerUnavailable(repo.fullName, kind, edgeCache, nowMs, waitUntilFn);
            return {
                alerts: [],
                status: {
                    source,
                    status: "unavailable",
                    detail: "Not enabled or app permission not granted",
                    count: 0,
                },
            };
        }
        if (!res.ok) {
            return {
                alerts: [],
                status: {
                    source,
                    status: "error",
                    detail: `HTTP ${res.status}`,
                    count: 0,
                },
            };
        }

        const raw = res.data;
        if (!Array.isArray(raw)) {
            return { alerts: [], status: { source, status: "ok", count: 0 } };
        }

        const alerts: SourceControlSecurityAlert[] = [];
        for (const item of raw) {
            if (!isRecord(item)) {
                continue;
            }
            const num = typeof item.number === "number" ? String(item.number) : "";
            const rule = isRecord(item.rule) ? item.rule : null;
            const title =
                kind === "code_scanning"
                    ? (rule && typeof rule.description === "string" && rule.description) ||
                      (rule && typeof rule.name === "string" && rule.name) ||
                      "Code scanning alert"
                    : typeof item.secret_type_display_name === "string"
                      ? `Exposed secret: ${item.secret_type_display_name}`
                      : "Secret scanning alert";
            const severity =
                kind === "secret"
                    ? "critical"
                    : normalizeSeverity(rule?.security_severity_level ?? rule?.severity);
            const ids = new Set<string>();
            collectAdvisoryIdsFromString(title, ids);
            alerts.push({
                repo: repo.fullName,
                id: `${repo.fullName}:${source}:${num}`,
                advisory_ids: Array.from(ids),
                source,
                kind,
                severity,
                state: "open",
                title,
                url: typeof item.html_url === "string" ? item.html_url : undefined,
                created_at: typeof item.created_at === "string" ? item.created_at : undefined,
            });
        }

        return {
            alerts,
            status: { source, status: "ok", count: alerts.length },
        };
    } catch (err) {
        console.warn("[source-control] failed to query security alerts", repo.fullName, kind, err);
        return {
            alerts: [],
            status: {
                source,
                status: "error",
                detail: "failed to query alerts",
                count: 0,
            },
        };
    }
}
