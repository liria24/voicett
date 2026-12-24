import type { H3Event } from "vite-hub/server";
import type {
    SecurityIncidentCounts,
    SecurityIncidentItem,
    SecurityIncidentStatus,
} from "../../../shared/types/security";
import {
    executeD1WriteBatch,
    isUniqueConstraintError,
    readD1Database,
} from "../d1";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../voicett/transport";
import { scheduleWaitUntil } from "../runtime-env";
import {
    compareSeverity,
    readAlertMinSeverity,
    sendDiscordSecurityAlert,
    shouldNotifyIncident,
} from "../security-notifier";
import {
    aggregateCounts,
    buildInsertEventStmt,
    clampString,
    emptyIncidentCounts,
    mapIncidentRow,
    normalizeIncidentSeverity,
    serializeBoundedJson,
    toIso,
} from "./config-mappers";
import {
    type CountRow,
    invalidateSecuritySnapshotCache,
    type ReportEventMeta,
    type SecurityEventInput,
    SecurityIncidentConflictError,
    type SecurityIncidentDbRow,
    type SecurityIncidentInput,
} from "./types";

export async function recordSecurityEvent(
    env: EnvRecord,
    input: SecurityEventInput,
): Promise<boolean> {
    const db = readD1Database(env);
    if (!db) {
        return false;
    }
    try {
        await buildInsertEventStmt(db, input).run();
        invalidateSecuritySnapshotCache();
        return true;
    } catch (err) {
        console.warn("[security-store] failed to record event", err);
        return false;
    }
}

export async function upsertSecurityIncident(
    env: EnvRecord,
    input: SecurityIncidentInput,
): Promise<{ incident: SecurityIncidentItem | null; created: boolean; notified: boolean }> {
    const db = readD1Database(env);
    if (!db) {
        return { incident: null, created: false, notified: false };
    }
    const nowSec = input.nowSec ?? Math.floor(Date.now() / 1000);
    const fingerprint = clampString(input.fingerprint, 160) ?? "generic";
    const title = clampString(input.title, 200) ?? "Security incident";
    const description = clampString(input.description, 1500) ?? title;
    const evidenceJson = serializeBoundedJson(input.evidence);

    try {
        const existing = await db
            .prepare(
                `SELECT *
                 FROM security_incidents
                 WHERE fingerprint = ? AND status IN ('open', 'acknowledged')
                 ORDER BY id DESC
                 LIMIT 1`,
            )
            .bind(fingerprint)
            .first<SecurityIncidentDbRow>();

        let row: SecurityIncidentDbRow | null = null;
        let created = false;
        let escalated = false;

        if (existing) {
            const prevSev = normalizeIncidentSeverity(existing.severity);
            const nextSev =
                compareSeverity(input.severity, prevSev) > 0 ? input.severity : prevSev;
            escalated = compareSeverity(nextSev, prevSev) > 0;

            row = await db
                .prepare(
                    `UPDATE security_incidents
                     SET severity = ?,
                         title = ?,
                         description = ?,
                         evidence_json = COALESCE(?, evidence_json),
                         occurrence_count = occurrence_count + 1,
                         last_seen_at = ?
                     WHERE id = ?
                     RETURNING *`,
                )
                .bind(nextSev, title, description, evidenceJson, nowSec, existing.id)
                .first<SecurityIncidentDbRow>();
        } else {
            // Single round-trip INSERT RETURNING; handles rare concurrent race against partial unique index.
            try {
                row = await db
                    .prepare(
                        `INSERT INTO security_incidents (
                            fingerprint, category, severity, status,
                            title, description, evidence_json,
                            occurrence_count, first_seen_at, last_seen_at
                        ) VALUES (?, ?, ?, 'open', ?, ?, ?, 1, ?, ?)
                        RETURNING *`,
                    )
                    .bind(
                        fingerprint,
                        input.category,
                        input.severity,
                        title,
                        description,
                        evidenceJson,
                        nowSec,
                        nowSec,
                    )
                    .first<SecurityIncidentDbRow>();
                created = true;
            } catch (insertErr) {
                if (!isUniqueConstraintError(insertErr)) {
                    throw insertErr;
                }
                const raced = await db
                    .prepare(
                        `SELECT *
                         FROM security_incidents
                         WHERE fingerprint = ? AND status IN ('open', 'acknowledged')
                         ORDER BY id DESC
                         LIMIT 1`,
                    )
                    .bind(fingerprint)
                    .first<SecurityIncidentDbRow>();
                if (raced) {
                    const prevSev = normalizeIncidentSeverity(raced.severity);
                    const nextSev =
                        compareSeverity(input.severity, prevSev) > 0 ? input.severity : prevSev;
                    escalated = compareSeverity(nextSev, prevSev) > 0;
                    row = await db
                        .prepare(
                            `UPDATE security_incidents
                             SET severity = ?,
                                 title = ?,
                                 description = ?,
                                 evidence_json = COALESCE(?, evidence_json),
                                 occurrence_count = occurrence_count + 1,
                                 last_seen_at = ?
                             WHERE id = ?
                             RETURNING *`,
                        )
                        .bind(nextSev, title, description, evidenceJson, nowSec, raced.id)
                        .first<SecurityIncidentDbRow>();
                }
            }
        }

        if (!row) {
            return { incident: null, created, notified: false };
        }
        invalidateSecuritySnapshotCache();

        const item = mapIncidentRow(row);
        let notified = false;
        if (input.notify !== false) {
            const minSeverity = readAlertMinSeverity(env);
            const shouldSend = shouldNotifyIncident({
                severity: item.severity,
                minSeverity,
                lastNotifiedAtSec: row.last_notified_at ? Number(row.last_notified_at) : null,
                nowSec,
                escalated,
            });
            if (shouldSend) {
                const res = await sendDiscordSecurityAlert(env, item, {
                    fetchImpl: input.fetchImpl,
                });
                if (res.sent) {
                    notified = true;
                    await db
                        .prepare(`UPDATE security_incidents SET last_notified_at = ? WHERE id = ?`)
                        .bind(nowSec, row.id)
                        .run();
                    item.last_notified_at = toIso(nowSec);
                }
            }
        }

        return { incident: item, created, notified };
    } catch (err) {
        console.warn("[security-store] failed to upsert incident", err);
        return { incident: null, created: false, notified: false };
    }
}

/**
 * Shared helper that upserts an incident and records a linked audit event in one call.
 */
export async function reportSecurityIncident(
    env: EnvRecord,
    incidentInput: SecurityIncidentInput,
    eventMeta: ReportEventMeta,
): Promise<{ incident: SecurityIncidentItem | null; created: boolean; notified: boolean }> {
    const res = await upsertSecurityIncident(env, incidentInput);
    await recordSecurityEvent(env, {
        occurredAtSec: incidentInput.nowSec,
        source: eventMeta.source,
        eventType: eventMeta.eventType,
        severity: incidentInput.severity,
        actorId: eventMeta.actorId,
        ipAddress: eventMeta.net?.ipAddress,
        country: eventMeta.net?.country,
        asn: eventMeta.net?.asn,
        userAgent: eventMeta.net?.userAgent,
        path: eventMeta.path ?? eventMeta.net?.path,
        summary: eventMeta.summary ?? incidentInput.title,
        metadata: eventMeta.metadata ?? incidentInput.evidence,
        incidentId: res.incident?.id,
    });
    return res;
}

/**
 * Non-blocking wrapper around `reportSecurityIncident` bound to Cloudflare Workers `waitUntil`.
 */
export function scheduleSecurityIncident(
    event: H3Event | undefined,
    env: EnvRecord,
    incidentInput: SecurityIncidentInput,
    eventMeta: ReportEventMeta,
): void {
    scheduleWaitUntil(event, reportSecurityIncident(env, incidentInput, eventMeta));
}

export async function resolveOpenIncidentsByFingerprint(
    env: EnvRecord,
    fingerprint: string,
    reason: string,
    options?: { nowSec?: number; notify?: boolean; fetchImpl?: FetchLike },
): Promise<number> {
    const db = readD1Database(env);
    if (!db) {
        return 0;
    }
    const nowSec = options?.nowSec ?? Math.floor(Date.now() / 1000);
    try {
        const res = await db
            .prepare(
                `UPDATE security_incidents
                 SET status = 'resolved',
                     resolved_at = ?,
                     resolved_by = 'auto-monitor',
                     resolution_note = ?
                 WHERE fingerprint = ? AND status IN ('open', 'acknowledged')
                 RETURNING *`,
            )
            .bind(nowSec, clampString(reason, 240), fingerprint)
            .all<SecurityIncidentDbRow>();

        const resolvedRows = res.results ?? [];
        if (resolvedRows.length === 0) {
            return 0;
        }
        invalidateSecuritySnapshotCache();

        const cleanReason = clampString(reason, 240);
        const eventStmts = resolvedRows.map((resolved) =>
            buildInsertEventStmt(db, {
                occurredAtSec: nowSec,
                source: "infra",
                eventType: "incident_auto_resolved",
                severity: "info",
                actorId: "auto-monitor",
                summary: `Incident #${resolved.id} auto-resolved${cleanReason ? `: ${cleanReason}` : ""}`,
                metadata: {
                    fingerprint: resolved.fingerprint,
                    category: resolved.category,
                    ...(cleanReason ? { reason: cleanReason } : {}),
                },
                incidentId: Number(resolved.id),
            }),
        );
        await executeD1WriteBatch(db, eventStmts);

        const firstNotified = resolvedRows.find((r) => Boolean(r.last_notified_at));
        if (options?.notify !== false && firstNotified) {
            await sendDiscordSecurityAlert(env, mapIncidentRow(firstNotified), {
                resolved: true,
                fetchImpl: options?.fetchImpl,
            });
        }
        return resolvedRows.length;
    } catch (err) {
        console.warn("[security-store] failed to resolve incident by fingerprint", err);
        return 0;
    }
}

export async function updateSecurityIncidentStatus(
    env: EnvRecord,
    id: number,
    status: SecurityIncidentStatus,
    actor: string,
    note?: string,
    nowSec = Math.floor(Date.now() / 1000),
): Promise<{ incident: SecurityIncidentItem | null; counts: SecurityIncidentCounts }> {
    const db = readD1Database(env);
    if (!db || !Number.isSafeInteger(id) || id <= 0) {
        return { incident: null, counts: emptyIncidentCounts() };
    }
    const resolvedAt = status === "resolved" || status === "false_positive" ? nowSec : null;
    const resolvedBy = resolvedAt ? clampString(actor, 96) : null;
    const cleanNote = clampString(note, 500);

    if (status === "open" || status === "acknowledged") {
        const check = await db
            .prepare(
                `SELECT target.fingerprint AS fingerprint, other.id AS active_id
                 FROM security_incidents AS target
                 LEFT JOIN security_incidents AS other
                   ON other.fingerprint = target.fingerprint
                  AND other.status IN ('open', 'acknowledged')
                  AND other.id != target.id
                 WHERE target.id = ?
                 LIMIT 1`,
            )
            .bind(id)
            .first<{ fingerprint: string; active_id: number | null }>();

        if (!check) {
            return { incident: null, counts: emptyIncidentCounts() };
        }
        if (check.active_id !== null && check.active_id !== undefined) {
            throw new SecurityIncidentConflictError(
                `Cannot reopen incident #${id}: active incident #${check.active_id} already exists for the same fingerprint.`,
                {
                    fingerprint: check.fingerprint,
                    activeIncidentId: Number(check.active_id),
                },
            );
        }
    }

    let updated: SecurityIncidentDbRow | null = null;
    try {
        updated = await db
            .prepare(
                `UPDATE security_incidents
                 SET status = ?,
                     resolved_at = ?,
                     resolved_by = ?,
                     resolution_note = COALESCE(?, resolution_note)
                 WHERE id = ?
                 RETURNING *`,
            )
            .bind(status, resolvedAt, resolvedBy, cleanNote, id)
            .first<SecurityIncidentDbRow>();
    } catch (err) {
        if (isUniqueConstraintError(err)) {
            throw new SecurityIncidentConflictError(
                `Cannot reopen incident #${id}: another active incident with the same fingerprint already exists.`,
            );
        }
        throw err;
    }

    if (!updated) {
        return { incident: null, counts: emptyIncidentCounts() };
    }
    invalidateSecuritySnapshotCache();

    const eventStmt = buildInsertEventStmt(db, {
        occurredAtSec: nowSec,
        source: "admin_api",
        eventType: "incident_status_updated",
        severity: "info",
        actorId: actor,
        summary: `Incident #${id} marked as ${status}`,
        metadata: cleanNote ? { status, note: cleanNote } : { status },
        incidentId: id,
    });
    const countsStmt = db.prepare(
        `SELECT status, severity, COUNT(*) AS cnt FROM security_incidents GROUP BY status, severity`,
    );

    let countRows: CountRow[] = [];
    if (typeof db.batch === "function") {
        const [, countRes] = await db.batch([eventStmt, countsStmt]);
        countRows = (countRes?.results as CountRow[] | undefined) ?? [];
    } else {
        await eventStmt.run();
        const res = await countsStmt.all<CountRow>();
        countRows = res.results ?? [];
    }

    return {
        incident: mapIncidentRow(updated),
        counts: aggregateCounts(countRows),
    };
}
