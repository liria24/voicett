import type { H3Event } from "vite-hub/server";
import type { FeedbackLinkedIssue } from "../../shared/types/source-control";
import type { AdminFeedbackListResponse, FeedbackFilter } from "../../shared/types/voicett";
import {
    assessPromptInjection,
    detectSensitiveSecretPatterns,
} from "../../shared/utils/prompt-injection";
import type { EnvRecord } from "./env";
import { scheduleSecurityIncident } from "./security-store";
import { resolveSourceControlConfig } from "./source-control-client";
import { readD1Database } from "./uptime-monitor";
import { fetchVoicettFeedback } from "./voicett-client";

interface FeedbackIssueDbRow {
    feedback_id: number;
    repo: string;
    issue_number: number;
    issue_url: string;
    issue_title: string;
    created_at: number;
}

function rowToLinkedIssue(row: FeedbackIssueDbRow): FeedbackLinkedIssue {
    return {
        feedback_id: Number(row.feedback_id),
        repo: row.repo,
        issue_number: Number(row.issue_number),
        issue_url: row.issue_url,
        issue_title: row.issue_title,
        created_at: new Date(Number(row.created_at) * 1000).toISOString(),
    };
}

/**
 * Fetches up to `limit` most-recent feedback-to-issue links in a single D1 query so callers can
 * overlap the D1 read with an upstream feedback list request without waiting for item IDs first.
 */
export async function listRecentFeedbackIssueLinks(
    env: EnvRecord,
    limit = 500,
): Promise<{ links: Map<number, FeedbackLinkedIssue>; truncated: boolean }> {
    const links = new Map<number, FeedbackLinkedIssue>();
    const db = readD1Database(env);
    if (!db) {
        return { links, truncated: false };
    }
    const clamped = Math.max(1, Math.min(1000, Math.trunc(limit)));
    try {
        const res = await db
            .prepare(
                `SELECT feedback_id, repo, issue_number, issue_url, issue_title, created_at
                 FROM feedback_issues
                 ORDER BY feedback_id DESC
                 LIMIT ?`,
            )
            .bind(clamped)
            .all<FeedbackIssueDbRow>();
        const rows = res.results ?? [];
        for (const row of rows) {
            const link = rowToLinkedIssue(row);
            links.set(link.feedback_id, link);
        }
        return { links, truncated: rows.length >= clamped };
    } catch {
        return { links, truncated: false };
    }
}

/**
 * Looks up persisted GitHub Issue links for a batch of feedback IDs from Cloudflare D1.
 * Gracefully returns an empty map when D1 is unavailable or the table is not yet migrated.
 */
export async function listFeedbackIssueLinks(
    env: EnvRecord,
    feedbackIds: readonly number[],
): Promise<Map<number, FeedbackLinkedIssue>> {
    const out = new Map<number, FeedbackLinkedIssue>();
    const db = readD1Database(env);
    if (!db || feedbackIds.length === 0) {
        return out;
    }

    const uniqueIds = Array.from(
        new Set(feedbackIds.filter((id) => Number.isSafeInteger(id) && id > 0)),
    );
    if (uniqueIds.length === 0) {
        return out;
    }

    // D1 allows at most 100 bound parameters per statement; chunk safely at 80.
    const CHUNK_SIZE = 80;
    try {
        for (let i = 0; i < uniqueIds.length; i += CHUNK_SIZE) {
            const chunk = uniqueIds.slice(i, i + CHUNK_SIZE);
            const placeholders = chunk.map(() => "?").join(", ");
            const res = await db
                .prepare(
                    `SELECT feedback_id, repo, issue_number, issue_url, issue_title, created_at
                     FROM feedback_issues
                     WHERE feedback_id IN (${placeholders})`,
                )
                .bind(...chunk)
                .all<FeedbackIssueDbRow>();
            for (const row of res.results ?? []) {
                const link = rowToLinkedIssue(row);
                out.set(link.feedback_id, link);
            }
        }
    } catch {
        // Degrade gracefully if migration hasn't run yet in a local/preview environment.
        return out;
    }
    return out;
}

export async function getFeedbackIssueLink(
    env: EnvRecord,
    feedbackId: number,
): Promise<FeedbackLinkedIssue | null> {
    const db = readD1Database(env);
    if (!db || !Number.isSafeInteger(feedbackId) || feedbackId <= 0) {
        return null;
    }
    try {
        const row = await db
            .prepare(
                `SELECT feedback_id, repo, issue_number, issue_url, issue_title, created_at
                 FROM feedback_issues
                 WHERE feedback_id = ?`,
            )
            .bind(feedbackId)
            .first<FeedbackIssueDbRow>();
        return row ? rowToLinkedIssue(row) : null;
    } catch {
        return null;
    }
}

export async function saveFeedbackIssueLink(
    env: EnvRecord,
    link: FeedbackLinkedIssue,
): Promise<boolean> {
    const db = readD1Database(env);
    if (!db) {
        return false;
    }
    const createdUnix = Math.floor((Date.parse(link.created_at) || Date.now()) / 1000);
    try {
        await db
            .prepare(
                `INSERT OR IGNORE INTO feedback_issues
                    (feedback_id, repo, issue_number, issue_url, issue_title, created_at)
                 VALUES (?, ?, ?, ?, ?, ?)`,
            )
            .bind(
                link.feedback_id,
                link.repo,
                link.issue_number,
                link.issue_url,
                link.issue_title,
                createdUnix,
            )
            .run();
        return true;
    } catch {
        return false;
    }
}

/**
 * Shared enriched feedback loader for Admin API and MCP `list_feedback`:
 * loads feedback items, merges D1 GitHub issue links, and annotates each entry with
 * indirect prompt injection risk scores.
 */
export async function listEnrichedFeedback(
    env: EnvRecord,
    status: FeedbackFilter,
    limit: number,
    options?: { refresh?: boolean },
): Promise<AdminFeedbackListResponse & { flagged_count: number }> {
    const scConfig = resolveSourceControlConfig(env);
    const [response, recent] = await Promise.all([
        fetchVoicettFeedback(env, status, limit, { refresh: options?.refresh }),
        listRecentFeedbackIssueLinks(env, 500),
    ]);
    const links = recent.links;
    if (recent.truncated) {
        const missingIds = response.items
            .map((item) => item.id)
            .filter((id) => !links.has(id));
        if (missingIds.length > 0) {
            const extra = await listFeedbackIssueLinks(env, missingIds);
            for (const [id, link] of extra) {
                links.set(id, link);
            }
        }
    }

    let flaggedCount = 0;
    const items = response.items.map((item) => {
        const linked = links.get(item.id);
        const securityRisk = assessPromptInjection(item.message, item.user_name, item.guild_name);
        if (securityRisk.risk_level === "medium" || securityRisk.risk_level === "high") {
            flaggedCount += 1;
        }
        return {
            ...item,
            ...(linked ? { linked_issue: linked } : {}),
            security_risk: securityRisk,
        };
    });

    return {
        ...response,
        issue_creation_enabled: scConfig.configured && !scConfig.readOnly,
        issue_repo: scConfig.repoFullName,
        items,
        flagged_count: flaggedCount,
    };
}

/**
 * Shared DLP guard for outbound GitHub issue creation (Admin API and MCP).
 * Returns matched rule IDs and asynchronously records a high-severity incident when blocked.
 */
export function checkFeedbackIssueDlp(params: {
    event?: H3Event;
    env: EnvRecord;
    feedbackId: number;
    title: string;
    body: string;
    source: "admin_api" | "mcp";
    actorId?: string;
    clientName?: string;
}): string[] {
    const hits = detectSensitiveSecretPatterns(params.title, params.body);
    if (hits.length === 0) {
        return hits;
    }
    scheduleSecurityIncident(
        params.event,
        params.env,
        {
            fingerprint: `dlp:${params.source}:feedback_issue:${params.feedbackId}`,
            category: "prompt_injection",
            severity: "high",
            title: `Blocked ${params.source === "mcp" ? "MCP " : ""}GitHub issue containing sensitive pattern (feedback #${params.feedbackId})`,
            description: `Outbound GitHub issue creation for feedback #${params.feedbackId} was blocked by DLP rules (${hits.join(", ")}).`,
            evidence: {
                feedback_id: params.feedbackId,
                matched_rules: hits.join(", "),
                source: params.source,
                ...(params.clientName ? { client: params.clientName } : {}),
                ...(params.actorId ? { actor: params.actorId } : {}),
            },
        },
        {
            source: params.source,
            eventType: "dlp_issue_blocked",
            actorId: params.actorId,
            path: params.source === "mcp" ? "mcp:create_feedback_issue" : "/api/admin/feedback/issue",
            summary: `Blocked issue creation for feedback #${params.feedbackId}: ${hits.join(", ")}`,
            metadata: { feedback_id: params.feedbackId, rules: hits, client: params.clientName },
        },
    );
    return hits;
}
