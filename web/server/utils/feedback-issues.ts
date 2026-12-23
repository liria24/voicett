import type { FeedbackLinkedIssue } from "../../shared/types/source-control";
import type { EnvRecord } from "./env";
import { readD1Database } from "./uptime-monitor";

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
