import type { H3Event } from "vite-hub/server";
import type { FeedbackLinkedIssue } from "../../shared/types/source-control";
import type {
    AdminFeedbackIssueCreateResponse,
    AdminFeedbackListResponse,
    FeedbackFilter,
} from "../../shared/types/voicett";
import {
    assessPromptInjection,
    detectSensitiveSecretPatterns,
} from "../../shared/utils/prompt-injection";
import { readD1Database } from "./d1";
import type { EnvRecord } from "./env";
import { scheduleSecurityIncident } from "./security-store";
import { createRepositoryIssue, resolveSourceControlConfig } from "./source-control-client";
import { fetchVoicettFeedback, updateVoicettFeedbackStatus } from "./voicett-client";

const PENDING_ISSUE_NUMBER = 0;
const PENDING_ISSUE_TITLE = "__pending__";
export const PENDING_ISSUE_RESERVATION_TTL_SECONDS = 60;

export type FeedbackIssueReservationResult =
    | { status: "reserved" }
    | { status: "already_linked"; linkedIssue: FeedbackLinkedIssue }
    | { status: "in_progress" }
    | { status: "no_db" };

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
                 WHERE issue_number > 0
                 ORDER BY feedback_id DESC
                 LIMIT ?`,
            )
            .bind(clamped)
            .all<FeedbackIssueDbRow>();
        const rows = res.results ?? [];
        for (const row of rows) {
            if (Number(row.issue_number) <= 0) {
                continue;
            }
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
                     WHERE feedback_id IN (${placeholders})
                       AND issue_number > 0`,
                )
                .bind(...chunk)
                .all<FeedbackIssueDbRow>();
            for (const row of res.results ?? []) {
                if (Number(row.issue_number) <= 0) {
                    continue;
                }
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
                 WHERE feedback_id = ?
                   AND issue_number > 0`,
            )
            .bind(feedbackId)
            .first<FeedbackIssueDbRow>();
        if (!row || Number(row.issue_number) <= 0) {
            return null;
        }
        return rowToLinkedIssue(row);
    } catch {
        return null;
    }
}

/**
 * Atomically reserves a `feedback_id` row (`issue_number = 0`) in D1 before calling the external
 * GitHub API so concurrent requests cannot create duplicate issues for the same feedback item.
 * Expired pending reservations (>60s old) are purged first to prevent permanent locks after crashes.
 */
export async function reserveFeedbackIssueCreation(
    env: EnvRecord,
    feedbackId: number,
    nowSec = Math.floor(Date.now() / 1000),
): Promise<FeedbackIssueReservationResult> {
    const db = readD1Database(env);
    if (!db || !Number.isSafeInteger(feedbackId) || feedbackId <= 0) {
        return { status: "no_db" };
    }
    const expiryCutoff = nowSec - PENDING_ISSUE_RESERVATION_TTL_SECONDS;
    try {
        await db
            .prepare(
                `DELETE FROM feedback_issues
                 WHERE issue_number = ?
                   AND created_at < ?`,
            )
            .bind(PENDING_ISSUE_NUMBER, expiryCutoff)
            .run();

        const insertRes = await db
            .prepare(
                `INSERT OR IGNORE INTO feedback_issues
                    (feedback_id, repo, issue_number, issue_url, issue_title, created_at)
                 VALUES (?, '', ?, '', ?, ?)`,
            )
            .bind(feedbackId, PENDING_ISSUE_NUMBER, PENDING_ISSUE_TITLE, nowSec)
            .run();

        if (Number(insertRes.meta?.changes ?? 0) > 0) {
            return { status: "reserved" };
        }

        const existing = await db
            .prepare(
                `SELECT feedback_id, repo, issue_number, issue_url, issue_title, created_at
                 FROM feedback_issues
                 WHERE feedback_id = ?`,
            )
            .bind(feedbackId)
            .first<FeedbackIssueDbRow>();

        if (existing && Number(existing.issue_number) > 0) {
            return { status: "already_linked", linkedIssue: rowToLinkedIssue(existing) };
        }
        return { status: "in_progress" };
    } catch (err) {
        console.warn("[feedback-issues] failed to reserve feedback issue creation", err);
        return { status: "no_db" };
    }
}

/**
 * Releases an uncommitted pending reservation (`issue_number = 0`) when external issue creation fails.
 */
export async function releaseFeedbackIssueReservation(
    env: EnvRecord,
    feedbackId: number,
): Promise<boolean> {
    const db = readD1Database(env);
    if (!db || !Number.isSafeInteger(feedbackId) || feedbackId <= 0) {
        return false;
    }
    try {
        const res = await db
            .prepare(
                `DELETE FROM feedback_issues
                 WHERE feedback_id = ?
                   AND issue_number = ?`,
            )
            .bind(feedbackId, PENDING_ISSUE_NUMBER)
            .run();
        return Number(res.meta?.changes ?? 0) > 0;
    } catch (err) {
        console.warn("[feedback-issues] failed to release feedback issue reservation", err);
        return false;
    }
}

/**
 * Commits a reserved `feedback_issues` row with the created GitHub issue metadata via `UPDATE`.
 * Falls back to `saveFeedbackIssueLink` if the pending reservation expired during a slow GitHub API call.
 */
export async function commitFeedbackIssueReservation(
    env: EnvRecord,
    link: FeedbackLinkedIssue,
): Promise<boolean> {
    const db = readD1Database(env);
    if (!db || !Number.isSafeInteger(link.issue_number) || link.issue_number <= 0) {
        return false;
    }
    const createdUnix = Math.floor((Date.parse(link.created_at) || Date.now()) / 1000);
    try {
        const res = await db
            .prepare(
                `UPDATE feedback_issues
                 SET repo = ?,
                     issue_number = ?,
                     issue_url = ?,
                     issue_title = ?,
                     created_at = ?
                 WHERE feedback_id = ?
                   AND issue_number = ?`,
            )
            .bind(
                link.repo,
                link.issue_number,
                link.issue_url,
                link.issue_title,
                createdUnix,
                link.feedback_id,
                PENDING_ISSUE_NUMBER,
            )
            .run();
        if (Number(res.meta?.changes ?? 0) > 0) {
            return true;
        }
        return await saveFeedbackIssueLink(env, link);
    } catch (err) {
        console.warn("[feedback-issues] failed to commit feedback issue reservation", err);
        return false;
    }
}

export async function saveFeedbackIssueLink(
    env: EnvRecord,
    link: FeedbackLinkedIssue,
): Promise<boolean> {
    const db = readD1Database(env);
    if (!db || !Number.isSafeInteger(link.issue_number) || link.issue_number <= 0) {
        return false;
    }
    const createdUnix = Math.floor((Date.parse(link.created_at) || Date.now()) / 1000);
    try {
        const res = await db
            .prepare(
                `INSERT INTO feedback_issues
                    (feedback_id, repo, issue_number, issue_url, issue_title, created_at)
                 VALUES (?, ?, ?, ?, ?, ?)
                 ON CONFLICT(feedback_id) DO UPDATE SET
                    repo = excluded.repo,
                    issue_number = excluded.issue_number,
                    issue_url = excluded.issue_url,
                    issue_title = excluded.issue_title,
                    created_at = excluded.created_at
                 WHERE feedback_issues.issue_number = 0`,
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
        return Number(res.meta?.changes ?? 0) > 0;
    } catch (err) {
        console.warn("[feedback-issues] failed to save feedback issue link", err);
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

export interface CreateFeedbackIssueWorkflowInput {
    event?: H3Event;
    env: EnvRecord;
    feedbackId: number;
    title: string;
    body: string;
    labels?: string[];
    resolveFeedback: boolean;
    source: "admin_api" | "mcp";
    actorId?: string;
    clientName?: string;
    waitUntil?: (promise: Promise<unknown>) => void;
}

export type CreateFeedbackIssueWorkflowResult =
    | { status: "dlp_blocked"; hits: string[] }
    | { status: "already_linked"; linkedIssue: FeedbackLinkedIssue }
    | { status: "in_progress" }
    | { status: "created"; response: AdminFeedbackIssueCreateResponse };

const LINK_SAVE_WARNING =
    "GitHub issue was created, but persisting the feedback-to-issue link in D1 failed. Avoid retrying immediately to prevent duplicate issues.";

/**
 * Unified Feedback -> GitHub Issue orchestrator shared by the Admin REST API and MCP tool.
 * Enforces DLP scanning, atomic D1 reservation (TOCTOU protection), rollback on upstream failure,
 * commit via UPDATE with explicit error logging/warning, and optional feedback resolution.
 */
export async function createFeedbackIssueWorkflow(
    input: CreateFeedbackIssueWorkflowInput,
): Promise<CreateFeedbackIssueWorkflowResult> {
    const {
        event,
        env,
        feedbackId,
        title,
        body,
        labels,
        resolveFeedback,
        source,
        actorId,
        clientName,
        waitUntil,
    } = input;

    const dlpHits = checkFeedbackIssueDlp({
        event,
        env,
        feedbackId,
        title,
        body,
        source,
        actorId,
        clientName,
    });
    if (dlpHits.length > 0) {
        return { status: "dlp_blocked", hits: dlpHits };
    }

    const reservation = await reserveFeedbackIssueCreation(env, feedbackId);
    if (reservation.status === "already_linked") {
        return { status: "already_linked", linkedIssue: reservation.linkedIssue };
    }
    if (reservation.status === "in_progress") {
        return { status: "in_progress" };
    }

    let created;
    try {
        created = await createRepositoryIssue(
            env,
            { title, body, labels },
            { waitUntil },
        );
    } catch (err) {
        if (reservation.status === "reserved") {
            await releaseFeedbackIssueReservation(env, feedbackId);
        }
        throw err;
    }

    const linkedIssue: FeedbackLinkedIssue = {
        feedback_id: feedbackId,
        repo: created.repo,
        issue_number: created.number,
        issue_url: created.url,
        issue_title: created.title,
        created_at: created.created_at,
    };

    const persistLink = () =>
        reservation.status === "reserved"
            ? commitFeedbackIssueReservation(env, linkedIssue)
            : saveFeedbackIssueLink(env, linkedIssue);

    const logPrefix = source === "mcp" ? "[mcp:create_feedback_issue]" : "[feedback-issue]";

    if (!resolveFeedback) {
        const linkSaved = await persistLink();
        if (!linkSaved) {
            console.error(`${logPrefix} failed to persist feedback-to-issue link`, {
                feedbackId,
                repo: linkedIssue.repo,
                issueNumber: linkedIssue.issue_number,
            });
        }
        return {
            status: "created",
            response: {
                linked_issue: linkedIssue,
                already_existed: false,
                resolved_feedback: false,
                link_saved: linkSaved,
                ...(!linkSaved ? { link_save_warning: LINK_SAVE_WARNING } : {}),
            },
        };
    }

    const [saveRes, updateRes] = await Promise.allSettled([
        persistLink(),
        updateVoicettFeedbackStatus(env, feedbackId, "resolved"),
    ]);
    const linkSaved = saveRes.status === "fulfilled" && saveRes.value === true;
    if (!linkSaved) {
        console.error(`${logPrefix} failed to persist feedback-to-issue link`, {
            feedbackId,
            repo: linkedIssue.repo,
            issueNumber: linkedIssue.issue_number,
            error: saveRes.status === "rejected" ? saveRes.reason : "write_returned_false",
        });
    }

    if (updateRes.status === "fulfilled") {
        const feedbackUpdate = updateRes.value;
        return {
            status: "created",
            response: {
                linked_issue: linkedIssue,
                already_existed: false,
                resolved_feedback: true,
                link_saved: linkSaved,
                ...(!linkSaved ? { link_save_warning: LINK_SAVE_WARNING } : {}),
                feedback_update: {
                    ...feedbackUpdate,
                    item: {
                        ...feedbackUpdate.item,
                        linked_issue: linkedIssue,
                    },
                },
            },
        };
    }

    return {
        status: "created",
        response: {
            linked_issue: linkedIssue,
            already_existed: false,
            resolved_feedback: false,
            link_saved: linkSaved,
            ...(!linkSaved ? { link_save_warning: LINK_SAVE_WARNING } : {}),
            resolve_warning:
                source === "mcp"
                    ? "GitHub issue was created, but resolving the feedback item failed."
                    : "GitHub issue was created, but resolving the feedback item failed. You can resolve it manually.",
        },
    };
}
