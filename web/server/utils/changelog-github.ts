import type {
    AdminChangelogGeneratePayload,
    AdminChangelogGenerateResponse,
    AdminChangelogItem,
    AdminChangelogRunsResponse,
    ChangelogWorkflowRun,
} from "../../shared/types/voicett";
import { resolveEdgeCacheOrigin } from "./edge-cache";
import { isRecord, readEnvString } from "./env";
import type { EnvRecord } from "./env";
import { cancelResponseBody, fetchJsonWithTimeout, fetchWithTimeout } from "./http-client";
import {
    createGitHubUserAgentFetch,
    getCachedInstallationToken,
    resolveSourceControlConfig,
} from "./source-control-client";

type GitHubFetchLike = NonNullable<Parameters<typeof createGitHubUserAgentFetch>[0]>;

export const CHANGELOG_DRAFT_WORKFLOW_FILE = "changelog-draft.yml";

const GITHUB_API_BASE = "https://api.github.com";
const GITHUB_REQUEST_TIMEOUT_MS = 10_000;

export function formatGitHubReleaseBody(
    entry: Pick<
        AdminChangelogItem,
        "version" | "title_ja" | "body_ja" | "title_en" | "body_en" | "git_from_ref"
    >,
    repoFullName: string,
    publicBaseUrl?: string,
): string {
    const sections: string[] = [];

    const hasEn = entry.body_en.trim().length > 0;
    const hasJa = entry.body_ja.trim().length > 0;

    if (hasEn) {
        if (entry.title_en.trim()) {
            sections.push(`## ${entry.title_en.trim()}\n\n${entry.body_en.trim()}`);
        } else {
            sections.push(entry.body_en.trim());
        }
    }

    if (hasJa) {
        const jaHeading = hasEn
            ? `## 日本語 (${entry.title_ja.trim()})`
            : `## ${entry.title_ja.trim()}`;
        sections.push(`${jaHeading}\n\n${entry.body_ja.trim()}`);
    }

    const footerLinks: string[] = [];
    const base = publicBaseUrl?.trim().replace(/\/+$/, "");
    if (base) {
        footerLinks.push(`**Web Changelog**: ${base}/changelog#${entry.version}`);
    }
    if (entry.git_from_ref?.trim() && repoFullName) {
        footerLinks.push(
            `**Full Changelog**: https://github.com/${repoFullName}/compare/${encodeURIComponent(entry.git_from_ref.trim())}...${encodeURIComponent(entry.version)}`,
        );
    }
    if (footerLinks.length > 0) {
        sections.push(`---\n${footerLinks.join("\n")}`);
    }

    return sections.join("\n\n");
}

async function resolveGitHubAuth(
    env: EnvRecord,
    fetchImpl?: GitHubFetchLike,
): Promise<
    | {
          ok: true;
          token: string;
          repoApiBase: string;
          repoFullName: string;
          readOnly: boolean;
          fetchFn: GitHubFetchLike;
      }
    | { ok: false; error: string }
> {
    const config = resolveSourceControlConfig(env);
    if (!config.configured) {
        return { ok: false, error: config.error ?? "GitHub App is not configured." };
    }
    const uaFetch = createGitHubUserAgentFetch(fetchImpl);
    const token = await getCachedInstallationToken(config, { fetchImpl: uaFetch });
    const repoApiBase = `${GITHUB_API_BASE}/repos/${encodeURIComponent(config.repoOwner)}/${encodeURIComponent(config.repoName)}`;
    return {
        ok: true,
        token,
        repoApiBase,
        repoFullName: config.repoFullName,
        readOnly: config.readOnly,
        fetchFn: uaFetch,
    };
}

function githubHeaders(token: string, jsonBody = false): Record<string, string> {
    const headers: Record<string, string> = {
        Authorization: `Bearer ${token}`,
        Accept: "application/vnd.github+json",
        "X-GitHub-Api-Version": "2022-11-28",
    };
    if (jsonBody) {
        headers["Content-Type"] = "application/json";
    }
    return headers;
}

export async function dispatchChangelogDraftWorkflow(
    env: EnvRecord,
    payload: AdminChangelogGeneratePayload,
    fetchImpl?: GitHubFetchLike,
): Promise<AdminChangelogGenerateResponse> {
    const auth = await resolveGitHubAuth(env, fetchImpl);
    if (!auth.ok) {
        throw new Error(auth.error);
    }
    if (auth.readOnly) {
        throw new Error("GitHub App integration is currently in read-only mode.");
    }
    const url = `${auth.repoApiBase}/actions/workflows/${encodeURIComponent(CHANGELOG_DRAFT_WORKFLOW_FILE)}/dispatches`;
    const inputs: Record<string, string> = {
        version: payload.version,
    };
    if (payload.notes?.trim()) {
        inputs.notes = payload.notes.trim().slice(0, 1000);
    }
    if (payload.from_ref?.trim()) {
        inputs.from_ref = payload.from_ref.trim().slice(0, 128);
    }

    await fetchWithTimeout(
        auth.fetchFn,
        url,
        {
            method: "POST",
            headers: githubHeaders(auth.token, true),
            body: JSON.stringify({
                ref: "main",
                inputs,
            }),
        },
        GITHUB_REQUEST_TIMEOUT_MS,
        async (res) => {
            if (!res.ok) {
                const text = await res.text().catch(() => "");
                throw new Error(
                    `GitHub workflow dispatch failed (HTTP ${res.status})${text ? `: ${text.slice(0, 200)}` : ""}`,
                );
            }
            await cancelResponseBody(res);
        },
    );

    return {
        dispatched: true,
        version: payload.version,
        repo: auth.repoFullName,
        workflow: CHANGELOG_DRAFT_WORKFLOW_FILE,
        actions_url: `https://github.com/${auth.repoFullName}/actions/workflows/${CHANGELOG_DRAFT_WORKFLOW_FILE}`,
    };
}

export async function fetchRecentChangelogWorkflowRuns(
    env: EnvRecord,
    limit = 8,
    fetchImpl?: GitHubFetchLike,
): Promise<AdminChangelogRunsResponse> {
    const auth = await resolveGitHubAuth(env, fetchImpl);
    if (!auth.ok) {
        return {
            configured: false,
            workflow: CHANGELOG_DRAFT_WORKFLOW_FILE,
            runs: [],
            error: auth.error,
        };
    }
    const perPage = Math.max(1, Math.min(20, Math.trunc(limit)));
    const url = `${auth.repoApiBase}/actions/workflows/${encodeURIComponent(CHANGELOG_DRAFT_WORKFLOW_FILE)}/runs?per_page=${perPage}`;
    try {
        const res = await fetchJsonWithTimeout(
            auth.fetchFn,
            url,
            {
                method: "GET",
                headers: githubHeaders(auth.token),
            },
            GITHUB_REQUEST_TIMEOUT_MS,
        );
        if (!res.ok) {
            return {
                configured: true,
                repo: auth.repoFullName,
                workflow: CHANGELOG_DRAFT_WORKFLOW_FILE,
                runs: [],
                error: `GitHub Actions runs request returned HTTP ${res.status}.`,
            };
        }
        const raw = res.data;
        const rawRuns = isRecord(raw) && Array.isArray(raw.workflow_runs) ? raw.workflow_runs : [];
        const runs: ChangelogWorkflowRun[] = [];
        for (const item of rawRuns) {
            if (!isRecord(item) || typeof item.id !== "number") {
                continue;
            }
            runs.push({
                id: item.id,
                run_number: typeof item.run_number === "number" ? item.run_number : 0,
                status: typeof item.status === "string" ? item.status : "unknown",
                conclusion: typeof item.conclusion === "string" ? item.conclusion : null,
                display_title:
                    typeof item.display_title === "string"
                        ? item.display_title
                        : typeof item.name === "string"
                          ? item.name
                          : CHANGELOG_DRAFT_WORKFLOW_FILE,
                html_url: typeof item.html_url === "string" ? item.html_url : "",
                created_at: typeof item.created_at === "string" ? item.created_at : "",
                updated_at: typeof item.updated_at === "string" ? item.updated_at : "",
            });
        }
        return {
            configured: true,
            repo: auth.repoFullName,
            workflow: CHANGELOG_DRAFT_WORKFLOW_FILE,
            runs,
        };
    } catch (err) {
        return {
            configured: true,
            repo: auth.repoFullName,
            workflow: CHANGELOG_DRAFT_WORKFLOW_FILE,
            runs: [],
            error: err instanceof Error ? err.message : "Failed to fetch GitHub Actions runs.",
        };
    }
}

export interface GitHubReleaseSyncResult {
    synced: boolean;
    releaseId?: number;
    releaseUrl?: string;
    syncedAt?: string;
    warning?: string;
}

/**
 * Idempotently creates or updates the GitHub Release and tag for a published changelog entry.
 * Uses the existing GitHub App installation token and explicit User-Agent.
 */
export async function syncChangelogToGitHubRelease(
    env: EnvRecord,
    entry: AdminChangelogItem,
    fetchImpl?: GitHubFetchLike,
): Promise<GitHubReleaseSyncResult> {
    const auth = await resolveGitHubAuth(env, fetchImpl);
    if (!auth.ok) {
        return { synced: false, warning: auth.error };
    }
    if (auth.readOnly) {
        return { synced: false, warning: "GitHub App integration is in read-only mode." };
    }

    const publicBaseUrl = readEnvString(env, "PUBLIC_BASE_URL") ?? resolveEdgeCacheOrigin();
    const releaseTitle = entry.title_en.trim()
        ? `${entry.version}: ${entry.title_en.trim()}`
        : `${entry.version}: ${entry.title_ja.trim()}`;
    const releaseBody = formatGitHubReleaseBody(entry, auth.repoFullName, publicBaseUrl);
    const targetCommitish = entry.git_to_sha?.trim() || "main";

    let existingReleaseId =
        entry.github_release_id && entry.github_release_id > 0 ? entry.github_release_id : 0;

    // Look up existing release by tag if ID isn't persisted yet so retries stay idempotent.
    if (!existingReleaseId) {
        try {
            const lookupRes = await fetchJsonWithTimeout(
                auth.fetchFn,
                `${auth.repoApiBase}/releases/tags/${encodeURIComponent(entry.version)}`,
                { method: "GET", headers: githubHeaders(auth.token) },
                GITHUB_REQUEST_TIMEOUT_MS,
            );
            if (
                lookupRes.ok &&
                isRecord(lookupRes.data) &&
                typeof lookupRes.data.id === "number" &&
                lookupRes.data.id > 0
            ) {
                existingReleaseId = lookupRes.data.id;
            }
        } catch {
            // Continue to create path below.
        }
    }

    const payload = {
        tag_name: entry.version,
        target_commitish: targetCommitish,
        name: releaseTitle,
        body: releaseBody,
        draft: false,
        prerelease: false,
    };

    const method = existingReleaseId > 0 ? "PATCH" : "POST";
    const endpoint =
        existingReleaseId > 0
            ? `${auth.repoApiBase}/releases/${existingReleaseId}`
            : `${auth.repoApiBase}/releases`;

    try {
        return await fetchWithTimeout(
            auth.fetchFn,
            endpoint,
            {
                method,
                headers: githubHeaders(auth.token, true),
                body: JSON.stringify(payload),
            },
            GITHUB_REQUEST_TIMEOUT_MS,
            async (res) => {
                if (!res.ok) {
                    const text = await res.text().catch(() => "");
                    return {
                        synced: false,
                        warning: `GitHub Release sync returned HTTP ${res.status}${text ? `: ${text.slice(0, 140)}` : ""}`,
                    };
                }
                const raw: unknown = await res.json();
                const releaseId =
                    isRecord(raw) && typeof raw.id === "number" ? raw.id : existingReleaseId;
                const releaseUrl =
                    isRecord(raw) && typeof raw.html_url === "string"
                        ? raw.html_url
                        : `https://github.com/${auth.repoFullName}/releases/tag/${encodeURIComponent(entry.version)}`;
                return {
                    synced: true,
                    releaseId,
                    releaseUrl,
                    syncedAt: new Date().toISOString(),
                };
            },
        );
    } catch (err) {
        return {
            synced: false,
            warning: err instanceof Error ? err.message : "GitHub Release request failed.",
        };
    }
}
