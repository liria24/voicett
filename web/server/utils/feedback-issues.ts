import { and, desc, eq, gt, inArray, lt, sql } from "drizzle-orm";
import { chunkParameters } from "vite-hub/database";
import type { H3Event } from "vite-hub/server";

import type { FeedbackLinkedIssue } from "../../shared/types/source-control";
import type {
    AdminFeedbackIssueCreateResponse,
    AdminFeedbackListResponse,
    FeedbackFilter,
} from "../../shared/types/voicett";
import { assessPromptInjection } from "../../shared/utils/prompt-injection";
import { feedbackIssues } from "../databases/default";
import { executeDrizzleBatch, readAffectedRows, resolveAppDatabase } from "./d1";
import type { EnvRecord } from "./env";
import type { FetchLike } from "./http-client";
import { scheduleSecurityIncident } from "./security-store";
import { runOutboundDlpGuard } from "./security/dlp";
import { createRepositoryIssue, resolveSourceControlConfig } from "./source-control-client";
import { fetchVoicettFeedback, updateVoicettFeedbackStatus } from "./voicett-client";

const PENDING_ISSUE_NUMBER = 0;
const PENDING_ISSUE_TITLE = "__pending__";
export const PENDING_ISSUE_RESERVATION_TTL_SECONDS = 60;
export const FEEDBACK_ISSUE_MAX_TITLE_LENGTH = 256;
export const FEEDBACK_ISSUE_MAX_BODY_LENGTH = 16_000;
export const FEEDBACK_ISSUE_MAX_LABELS = 10;
export const FEEDBACK_ISSUE_MAX_LABEL_LENGTH = 50;

/**
 * Normalizes, deduplicates, and caps outbound GitHub issue labels shared between Admin API and MCP.
 */
export function normalizeFeedbackIssueLabels(raw: unknown): string[] {
    if (!Array.isArray(raw)) {
        return [];
    }
    const labels: string[] = [];
    for (const entry of raw) {
        if (typeof entry !== "string") {
            continue;
        }
        const cleaned = entry.trim();
        if (
            cleaned.length > 0 &&
            cleaned.length <= FEEDBACK_ISSUE_MAX_LABEL_LENGTH &&
            !labels.includes(cleaned)
        ) {
            labels.push(cleaned);
        }
        if (labels.length >= FEEDBACK_ISSUE_MAX_LABELS) {
            break;
        }
    }
    return labels;
}

export type FeedbackIssueReservationResult =
    | { status: "reserved" }
    | { status: "already_linked"; linkedIssue: FeedbackLinkedIssue }
    | { status: "in_progress" }
    | { status: "no_db" };

type FeedbackIssueRow = typeof feedbackIssues.$inferSelect;

function rowToLinkedIssue(row: FeedbackIssueRow): FeedbackLinkedIssue {
    return {
        feedback_id: Number(row.feedbackId),
        repo: row.repo,
        issue_number: Number(row.issueNumber),
        issue_url: row.issueUrl,
        issue_title: row.issueTitle,
        created_at: new Date(Number(row.createdAt) * 1000).toISOString(),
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
    const db = resolveAppDatabase(env);
    if (!db) {
        return { links, truncated: false };
    }
    const clamped = Math.max(1, Math.min(1000, Math.trunc(limit)));
    try {
        const rows = await db
            .select()
            .from(feedbackIssues)
            .where(gt(feedbackIssues.issueNumber, 0))
            .orderBy(desc(feedbackIssues.feedbackId))
            .limit(clamped);
        for (const row of rows) {
            if (Number(row.issueNumber) <= 0) {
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
    const db = resolveAppDatabase(env);
    if (!db || feedbackIds.length === 0) {
        return out;
    }

    const uniqueIds = Array.from(
        new Set(feedbackIds.filter((id) => Number.isSafeInteger(id) && id > 0)),
    );
    if (uniqueIds.length === 0) {
        return out;
    }

    // Reserve 1 parameter for the `issue_number > 0` predicate so each query stays <= 100 D1 params,
    // and execute all chunks in a single `db.batch()` round-trip.
    try {
        const chunkQueries = chunkParameters(uniqueIds, { reserved: 1 }).map((chunk) =>
            db
                .select()
                .from(feedbackIssues)
                .where(
                    and(
                        inArray(feedbackIssues.feedbackId, chunk),
                        gt(feedbackIssues.issueNumber, 0),
                    ),
                ),
        );
        const batchResults = (await executeDrizzleBatch(db, chunkQueries)) as FeedbackIssueRow[][];
        for (const rows of batchResults) {
            for (const row of rows ?? []) {
                if (Number(row.issueNumber) <= 0) {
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
    const db = resolveAppDatabase(env);
    if (!db || !Number.isSafeInteger(feedbackId) || feedbackId <= 0) {
        return null;
    }
    try {
        const [row] = await db
            .select()
            .from(feedbackIssues)
            .where(
                and(eq(feedbackIssues.feedbackId, feedbackId), gt(feedbackIssues.issueNumber, 0)),
            )
            .limit(1);
        if (!row || Number(row.issueNumber) <= 0) {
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
    const db = resolveAppDatabase(env);
    if (!db || !Number.isSafeInteger(feedbackId) || feedbackId <= 0) {
        return { status: "no_db" };
    }
    const expiryCutoff = nowSec - PENDING_ISSUE_RESERVATION_TTL_SECONDS;
    try {
        // Atomically purge expired pending reservations and insert our reservation in 1 D1 batch RTT.
        const [, insertRes] = await db.batch([
            db
                .delete(feedbackIssues)
                .where(
                    and(
                        eq(feedbackIssues.issueNumber, PENDING_ISSUE_NUMBER),
                        lt(feedbackIssues.createdAt, expiryCutoff),
                    ),
                ),
            db
                .insert(feedbackIssues)
                .values({
                    feedbackId,
                    repo: "",
                    issueNumber: PENDING_ISSUE_NUMBER,
                    issueUrl: "",
                    issueTitle: PENDING_ISSUE_TITLE,
                    createdAt: nowSec,
                })
                .onConflictDoNothing(),
        ]);

        if (readAffectedRows(insertRes) > 0) {
            return { status: "reserved" };
        }

        const [existing] = await db
            .select()
            .from(feedbackIssues)
            .where(eq(feedbackIssues.feedbackId, feedbackId))
            .limit(1);

        if (existing && Number(existing.issueNumber) > 0) {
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
    const db = resolveAppDatabase(env);
    if (!db || !Number.isSafeInteger(feedbackId) || feedbackId <= 0) {
        return false;
    }
    try {
        const res = await db
            .delete(feedbackIssues)
            .where(
                and(
                    eq(feedbackIssues.feedbackId, feedbackId),
                    eq(feedbackIssues.issueNumber, PENDING_ISSUE_NUMBER),
                ),
            );
        return readAffectedRows(res) > 0;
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
    const db = resolveAppDatabase(env);
    if (!db || !Number.isSafeInteger(link.issue_number) || link.issue_number <= 0) {
        return false;
    }
    const createdUnix = Math.floor((Date.parse(link.created_at) || Date.now()) / 1000);
    try {
        const res = await db
            .update(feedbackIssues)
            .set({
                repo: link.repo,
                issueNumber: link.issue_number,
                issueUrl: link.issue_url,
                issueTitle: link.issue_title,
                createdAt: createdUnix,
            })
            .where(
                and(
                    eq(feedbackIssues.feedbackId, link.feedback_id),
                    eq(feedbackIssues.issueNumber, PENDING_ISSUE_NUMBER),
                ),
            );
        if (readAffectedRows(res) > 0) {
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
    const db = resolveAppDatabase(env);
    if (!db || !Number.isSafeInteger(link.issue_number) || link.issue_number <= 0) {
        return false;
    }
    const createdUnix = Math.floor((Date.parse(link.created_at) || Date.now()) / 1000);
    try {
        const res = await db
            .insert(feedbackIssues)
            .values({
                feedbackId: link.feedback_id,
                repo: link.repo,
                issueNumber: link.issue_number,
                issueUrl: link.issue_url,
                issueTitle: link.issue_title,
                createdAt: createdUnix,
            })
            .onConflictDoUpdate({
                target: feedbackIssues.feedbackId,
                set: {
                    repo: sql`excluded.repo`,
                    issueNumber: sql`excluded.issue_number`,
                    issueUrl: sql`excluded.issue_url`,
                    issueTitle: sql`excluded.issue_title`,
                    createdAt: sql`excluded.created_at`,
                },
                setWhere: eq(feedbackIssues.issueNumber, PENDING_ISSUE_NUMBER),
            });
        return readAffectedRows(res) > 0;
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
        const missingIds = response.items.map((item) => item.id).filter((id) => !links.has(id));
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
        const securityRisk = assessPromptInjection(item.message);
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
 * Deletes any persisted feedback-to-issue link in D1 when an admin manually deletes a feedback item.
 */
export async function deleteFeedbackIssueLink(
    env: EnvRecord,
    feedbackId: number,
): Promise<boolean> {
    const db = resolveAppDatabase(env);
    if (!db || !Number.isSafeInteger(feedbackId) || feedbackId <= 0) {
        return false;
    }
    try {
        const res = await db
            .delete(feedbackIssues)
            .where(eq(feedbackIssues.feedbackId, feedbackId));
        return readAffectedRows(res) > 0;
    } catch (err) {
        // Best-effort cleanup when D1 table is absent or temporarily unavailable.
        console.warn("[feedback-issues] failed to delete feedback issue link", {
            feedbackId,
            error: err instanceof Error ? err.message : String(err),
        });
        return false;
    }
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
    return runOutboundDlpGuard({
        event: params.event,
        env: params.env,
        fields: [params.title, params.body],
        fingerprint: `dlp:${params.source}:feedback_issue:${params.feedbackId}`,
        title: `Blocked ${params.source === "mcp" ? "MCP " : ""}GitHub issue containing sensitive pattern (feedback #${params.feedbackId})`,
        descriptionPrefix: `Outbound GitHub issue creation for feedback #${params.feedbackId} was blocked by DLP rules`,
        evidence: {
            feedback_id: params.feedbackId,
            source: params.source,
            ...(params.clientName ? { client: params.clientName } : {}),
        },
        source: params.source,
        eventType: "dlp_issue_blocked",
        actorId: params.actorId,
        path: params.source === "mcp" ? "mcp:create_feedback_issue" : "/api/admin/feedback/issue",
        summaryPrefix: `Blocked issue creation for feedback #${params.feedbackId}`,
        metadata: { feedback_id: params.feedbackId, client: params.clientName },
    });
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
    fetchImpl?: FetchLike;
    waitUntil?: (promise: Promise<unknown>) => void;
}

export type CreateFeedbackIssueWorkflowResult =
    | { status: "dlp_blocked"; hits: string[] }
    | { status: "prompt_injection_blocked"; riskLevel: "medium" | "high"; signals: string[] }
    | { status: "feedback_verification_failed"; reason: string }
    | { status: "already_linked"; linkedIssue: FeedbackLinkedIssue }
    | { status: "in_progress" }
    | { status: "created"; response: AdminFeedbackIssueCreateResponse };

const LINK_SAVE_WARNING =
    "GitHub issue was created, but persisting the feedback-to-issue link in D1 failed. Avoid retrying immediately to prevent duplicate issues.";

async function verifyMcpFeedbackPromptInjectionSafe(params: {
    event?: H3Event;
    env: EnvRecord;
    feedbackId: number;
    actorId?: string;
    clientName?: string;
    fetchImpl?: FetchLike;
}): Promise<
    | { ok: true }
    | { status: "prompt_injection_blocked"; riskLevel: "medium" | "high"; signals: string[] }
    | { status: "feedback_verification_failed"; reason: string }
> {
    const { event, env, feedbackId, actorId, clientName, fetchImpl } = params;
    let feedbackList: AdminFeedbackListResponse;
    try {
        feedbackList = await fetchVoicettFeedback(env, "all", 200, {
            refresh: true,
            fetchImpl,
        });
    } catch {
        return {
            status: "feedback_verification_failed",
            reason: `Unable to verify feedback #${feedbackId} from the voicett bot before creating an issue via MCP.`,
        };
    }

    const target = feedbackList.items.find((item) => item.id === feedbackId);
    if (!target) {
        return {
            status: "feedback_verification_failed",
            reason: `Feedback #${feedbackId} was not found among recent submissions and cannot be verified for MCP issue creation.`,
        };
    }

    const assessment = assessPromptInjection(target.message);
    if (assessment.risk_level === "medium" || assessment.risk_level === "high") {
        const joinedSignals = assessment.signals.join(", ");
        scheduleSecurityIncident(
            event,
            env,
            {
                fingerprint: `mcp:prompt_injection_blocked:${feedbackId}`,
                category: "prompt_injection",
                severity: "high",
                title: `Blocked MCP issue creation for flagged feedback #${feedbackId}`,
                description: `Refused MCP create_feedback_issue for feedback #${feedbackId} because prompt injection heuristics flagged it as ${assessment.risk_level} (${joinedSignals}). Manual review in /admin/feedback is required.`,
                evidence: {
                    feedback_id: feedbackId,
                    risk_level: assessment.risk_level,
                    score: assessment.score,
                    signals: joinedSignals,
                    source: "mcp",
                    ...(clientName ? { client: clientName } : {}),
                    ...(actorId ? { actor: actorId } : {}),
                },
            },
            {
                source: "mcp",
                eventType: "mcp_prompt_injection_blocked",
                actorId,
                path: "mcp:create_feedback_issue",
                summary: `Blocked MCP create_feedback_issue for feedback #${feedbackId} (${assessment.risk_level}: ${joinedSignals})`,
                metadata: {
                    feedback_id: feedbackId,
                    risk_level: assessment.risk_level,
                    signals: assessment.signals,
                    client: clientName,
                },
                alwaysRecordEvent: true,
            },
        );
        return {
            status: "prompt_injection_blocked",
            riskLevel: assessment.risk_level,
            signals: assessment.signals,
        };
    }

    return { ok: true };
}

/**
 * Unified Feedback -> GitHub Issue orchestrator shared by the Admin REST API and MCP tool.
 * Enforces DLP scanning, server-side prompt-injection blocking for MCP calls, atomic D1
 * reservation (TOCTOU protection), rollback on upstream failure, commit via UPDATE with explicit
 * error logging/warning, and optional feedback resolution.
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
        fetchImpl,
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

    if (source === "mcp") {
        const safety = await verifyMcpFeedbackPromptInjectionSafe({
            event,
            env,
            feedbackId,
            actorId,
            clientName,
            fetchImpl,
        });
        if (!("ok" in safety)) {
            return safety;
        }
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
        created = await createRepositoryIssue(env, { title, body, labels }, { waitUntil });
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
        updateVoicettFeedbackStatus(env, feedbackId, "resolved", { fetchImpl }),
    ]);
    const linkSaved = saveRes.status === "fulfilled" && saveRes.value === true;
    if (!linkSaved) {
        const reason: unknown =
            saveRes.status === "rejected" ? saveRes.reason : "write_returned_false";
        console.error(`${logPrefix} failed to persist feedback-to-issue link`, {
            feedbackId,
            repo: linkedIssue.repo,
            issueNumber: linkedIssue.issue_number,
            error: reason,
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
