import { and, desc, eq, inArray, ne, sql } from "drizzle-orm";
import { alias } from "drizzle-orm/sqlite-core";
import type { H3Event } from "vite-hub/server";

import type {
    SecurityIncidentCounts,
    SecurityIncidentItem,
    SecurityIncidentStatus,
} from "../../../shared/types/security";
import {
    isPermanentSuppressionFingerprint,
    TEMPORARY_FP_SUPPRESSION_SECONDS,
} from "../../../shared/utils/security-suppression";
import { securityIncidents } from "../../databases/default";
import {
    syncSecurityEventSearchRow,
    syncSecurityEventSearchRows,
    syncSecurityIncidentSearchRow,
} from "../admin-search";
import type { SecurityEventSearchRow } from "../admin-search";
import { executeDrizzleBatch, isUniqueConstraintError, resolveAppDatabase } from "../d1";
import type { VoicettDatabase } from "../d1";
import type { EnvRecord } from "../env";
import type { FetchLike } from "../http-client";
import { scheduleWaitUntil } from "../runtime-env";
import { resolveSecurityAlertDeliveryTarget } from "./alert-config";
import { validateSecurityAssignee } from "./assignees";
import {
    aggregateCounts,
    buildIncidentCountsQuery,
    buildInsertEventQuery,
    clampString,
    emptyIncidentCounts,
    mapIncidentRow,
    normalizeIncidentSeverity,
    serializeBoundedJson,
    toIso,
} from "./config-mappers";
import { compareSeverity, sendDiscordSecurityAlert, shouldNotifyIncident } from "./notifier";
import {
    invalidateSecuritySnapshotCache,
    SecurityIncidentConflictError,
    SecurityIncidentValidationError,
} from "./types";
import type {
    ReportEventMeta,
    SecurityEventInput,
    SecurityIncidentDbRow,
    SecurityIncidentInput,
} from "./types";

const ACTIVE_STATUSES = ["open"] as const;
const MAX_CANDIDATE_FINGERPRINTS = 8;

function buildCandidateFingerprints(
    primary: string,
    aliases?: readonly string[],
): [string, ...string[]] {
    const unique = new Set<string>([primary]);
    if (aliases) {
        for (const raw of aliases) {
            const clean = clampString(raw, 160);
            if (clean) {
                unique.add(clean);
                if (unique.size >= MAX_CANDIDATE_FINGERPRINTS) {
                    break;
                }
            }
        }
    }
    return Array.from(unique) as [string, ...string[]];
}

function fingerprintMatchCondition(candidates: readonly string[]) {
    return candidates.length === 1
        ? eq(securityIncidents.fingerprint, candidates[0]!)
        : inArray(securityIncidents.fingerprint, [...candidates]);
}

async function incrementActiveIncident(
    db: VoicettDatabase,
    existing: SecurityIncidentDbRow,
    params: {
        severity: SecurityIncidentInput["severity"];
        title: string;
        description: string;
        evidenceJson: string | null;
        nowSec: number;
    },
): Promise<{ row: SecurityIncidentDbRow | undefined; escalated: boolean }> {
    const prevSev = normalizeIncidentSeverity(existing.severity);
    const nextSev = compareSeverity(params.severity, prevSev) > 0 ? params.severity : prevSev;
    const escalated = compareSeverity(nextSev, prevSev) > 0;
    const [updated] = await db
        .update(securityIncidents)
        .set({
            severity: nextSev,
            // On severity escalation, clear lastNotifiedAt so a transient webhook failure
            // or tick cap never permanently drops the escalation alert.
            ...(escalated ? { status: "open", lastNotifiedAt: null } : {}),
            title: params.title,
            description: params.description,
            evidenceJson: sql`COALESCE(${params.evidenceJson}, ${securityIncidents.evidenceJson})`,
            occurrenceCount: sql`${securityIncidents.occurrenceCount} + 1`,
            lastSeenAt: params.nowSec,
        })
        .where(eq(securityIncidents.id, existing.id))
        .returning();
    return { row: updated, escalated };
}

export interface UpsertSecurityIncidentResult {
    incident: SecurityIncidentItem | null;
    created: boolean;
    notified: boolean;
    escalated: boolean;
    suppressed: boolean;
}

export async function recordSecurityEvent(
    env: EnvRecord,
    input: SecurityEventInput,
): Promise<boolean> {
    const db = resolveAppDatabase(env);
    if (!db) {
        return false;
    }
    try {
        const [inserted] = await buildInsertEventQuery(db, input);
        invalidateSecuritySnapshotCache();
        if (inserted) {
            await syncSecurityEventSearchRow(db, inserted);
        }
        return true;
    } catch (err) {
        console.warn("[security-store] failed to record event", err);
        return false;
    }
}

export async function upsertSecurityIncident(
    env: EnvRecord,
    input: SecurityIncidentInput,
): Promise<UpsertSecurityIncidentResult> {
    const db = resolveAppDatabase(env);
    if (!db) {
        return {
            incident: null,
            created: false,
            notified: false,
            escalated: false,
            suppressed: false,
        };
    }
    const nowSec = input.nowSec ?? Math.floor(Date.now() / 1000);
    const fingerprint = clampString(input.fingerprint, 160) ?? "generic";
    const candidateFingerprints = buildCandidateFingerprints(fingerprint, input.aliasFingerprints);
    const title = clampString(input.title, 200) ?? "Security incident";
    const description = clampString(input.description, 1500) ?? title;
    const evidenceJson = serializeBoundedJson(input.evidence);

    try {
        const [existing] = await db
            .select()
            .from(securityIncidents)
            .where(
                and(
                    fingerprintMatchCondition(candidateFingerprints),
                    inArray(securityIncidents.status, [...ACTIVE_STATUSES]),
                ),
            )
            .orderBy(desc(securityIncidents.id))
            .limit(1);

        let row: SecurityIncidentDbRow | undefined;
        let created = false;
        let escalated = false;

        if (existing) {
            ({ row, escalated } = await incrementActiveIncident(db, existing, {
                severity: input.severity,
                title,
                description,
                evidenceJson,
                nowSec,
            }));
        } else {
            const [dismissed] = await db
                .select()
                .from(securityIncidents)
                .where(
                    and(
                        fingerprintMatchCondition(candidateFingerprints),
                        eq(securityIncidents.status, "dismissed"),
                    ),
                )
                .orderBy(desc(securityIncidents.resolvedAt), desc(securityIncidents.id))
                .limit(1);

            if (dismissed) {
                const isPermanent =
                    isPermanentSuppressionFingerprint(fingerprint) ||
                    isPermanentSuppressionFingerprint(dismissed.fingerprint);
                // Anchor the 24h window to resolvedAt (or immutable firstSeenAt if resolvedAt is NULL)
                // so bumping lastSeenAt never slides the mute window forward indefinitely.
                const suppressedAtSec = Number(dismissed.resolvedAt ?? dismissed.firstSeenAt);
                const escalatedBeyondDismissed =
                    compareSeverity(input.severity, normalizeIncidentSeverity(dismissed.severity)) >
                    0;
                const withinTemporaryWindow =
                    !escalatedBeyondDismissed &&
                    nowSec - suppressedAtSec < TEMPORARY_FP_SUPPRESSION_SECONDS;

                if (isPermanent) {
                    // Permanent entity suppressions (e.g. dismissed CVEs) short-circuit with zero
                    // D1 writes so 30m polling neither burns writes nor floats muted rows in lists.
                    return {
                        incident: mapIncidentRow(dismissed),
                        created: false,
                        notified: false,
                        escalated: false,
                        suppressed: true,
                    };
                }

                if (withinTemporaryWindow) {
                    const [updatedDismissed] = await db
                        .update(securityIncidents)
                        .set({
                            occurrenceCount: sql`${securityIncidents.occurrenceCount} + 1`,
                            lastSeenAt: nowSec,
                        })
                        .where(
                            and(
                                eq(securityIncidents.id, dismissed.id),
                                eq(securityIncidents.status, "dismissed"),
                            ),
                        )
                        .returning();
                    if (updatedDismissed) {
                        invalidateSecuritySnapshotCache();
                        return {
                            incident: mapIncidentRow(updatedDismissed),
                            created: false,
                            notified: false,
                            escalated: false,
                            suppressed: true,
                        };
                    }
                    // If the row was concurrently reopened/changed, fall through to normal handling.
                }
            }

            // Single round-trip INSERT RETURNING; handles rare concurrent race against partial unique index.
            try {
                const [inserted] = await db
                    .insert(securityIncidents)
                    .values({
                        fingerprint,
                        category: input.category,
                        severity: input.severity,
                        status: "open",
                        title,
                        description,
                        evidenceJson,
                        occurrenceCount: 1,
                        firstSeenAt: nowSec,
                        lastSeenAt: nowSec,
                    })
                    .returning();
                row = inserted;
                created = true;
            } catch (insertErr) {
                if (!isUniqueConstraintError(insertErr)) {
                    throw insertErr;
                }
                const [raced] = await db
                    .select()
                    .from(securityIncidents)
                    .where(
                        and(
                            fingerprintMatchCondition(candidateFingerprints),
                            inArray(securityIncidents.status, [...ACTIVE_STATUSES]),
                        ),
                    )
                    .orderBy(desc(securityIncidents.id))
                    .limit(1);
                if (raced) {
                    ({ row, escalated } = await incrementActiveIncident(db, raced, {
                        severity: input.severity,
                        title,
                        description,
                        evidenceJson,
                        nowSec,
                    }));
                }
            }
        }

        if (!row) {
            return {
                incident: null,
                created,
                notified: false,
                escalated,
                suppressed: false,
            };
        }
        invalidateSecuritySnapshotCache();
        await syncSecurityIncidentSearchRow(db, row);

        const item = mapIncidentRow(row);
        let notified = false;
        if (input.notify !== false) {
            const delivery = await resolveSecurityAlertDeliveryTarget(env);
            const shouldSend = shouldNotifyIncident({
                severity: item.severity,
                minSeverity: delivery.alertMinSeverity,
                lastNotifiedAtSec: row.lastNotifiedAt ? Number(row.lastNotifiedAt) : null,
                nowSec,
                escalated,
                status: item.status,
                category: item.category,
                fingerprint: item.fingerprint,
            });
            if (shouldSend && delivery.webhookUrl) {
                const res = await sendDiscordSecurityAlert(env, item, {
                    fetchImpl: input.fetchImpl,
                    webhookUrl: delivery.webhookUrl,
                });
                if (res.sent) {
                    notified = true;
                    await db
                        .update(securityIncidents)
                        .set({ lastNotifiedAt: nowSec })
                        .where(eq(securityIncidents.id, row.id));
                    item.last_notified_at = toIso(nowSec);
                }
            }
        }

        return { incident: item, created, notified, escalated, suppressed: false };
    } catch (err) {
        console.warn("[security-store] failed to upsert incident", err);
        return {
            incident: null,
            created: false,
            notified: false,
            escalated: false,
            suppressed: false,
        };
    }
}

/**
 * Shared helper that upserts an incident and records a linked audit event in one call.
 */
export async function reportSecurityIncident(
    env: EnvRecord,
    incidentInput: SecurityIncidentInput,
    eventMeta: ReportEventMeta,
): Promise<UpsertSecurityIncidentResult> {
    const res = await upsertSecurityIncident(env, incidentInput);
    if (res.suppressed && !eventMeta.alwaysRecordEvent) {
        return res;
    }
    if (
        !eventMeta.alwaysRecordEvent &&
        eventMeta.recordEventOnRepeat === false &&
        !res.created &&
        !res.escalated &&
        !res.notified
    ) {
        return res;
    }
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
    const db = resolveAppDatabase(env);
    if (!db) {
        return 0;
    }
    const nowSec = options?.nowSec ?? Math.floor(Date.now() / 1000);
    const cleanReason = clampString(reason, 240);
    try {
        const resolvedRows = await db
            .update(securityIncidents)
            .set({
                status: "resolved",
                resolvedAt: nowSec,
                resolvedBy: "auto-monitor",
                resolutionNote: cleanReason,
            })
            .where(
                and(
                    eq(securityIncidents.fingerprint, fingerprint),
                    inArray(securityIncidents.status, [...ACTIVE_STATUSES]),
                ),
            )
            .returning();

        if (resolvedRows.length === 0) {
            return 0;
        }
        invalidateSecuritySnapshotCache();

        const eventQueries = resolvedRows.map((resolved) =>
            buildInsertEventQuery(db, {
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
        const batchResults = await executeDrizzleBatch(db, eventQueries);
        const insertedEvents: SecurityEventSearchRow[] = [];
        for (const res of batchResults) {
            if (Array.isArray(res) && res[0]) {
                insertedEvents.push(res[0] as SecurityEventSearchRow);
            }
        }
        await syncSecurityEventSearchRows(db, insertedEvents);

        const firstNotified = resolvedRows.find((r) => Boolean(r.lastNotifiedAt));
        if (options?.notify !== false && firstNotified) {
            const delivery = await resolveSecurityAlertDeliveryTarget(env);
            if (delivery.webhookUrl) {
                await sendDiscordSecurityAlert(env, mapIncidentRow(firstNotified), {
                    resolved: true,
                    fetchImpl: options?.fetchImpl,
                    webhookUrl: delivery.webhookUrl,
                });
            }
        }
        return resolvedRows.length;
    } catch (err) {
        console.warn("[security-store] failed to resolve incident by fingerprint", err);
        return 0;
    }
}

export interface UpdateSecurityIncidentInput {
    id: number;
    status?: SecurityIncidentStatus;
    assigneeId?: string | null;
    resolutionNote?: string;
    actor: string;
    source?: "admin_api" | "mcp";
    nowSec?: number;
    waitUntil?: (promise: Promise<unknown>) => void;
}

export async function updateSecurityIncident(
    env: EnvRecord,
    input: UpdateSecurityIncidentInput,
): Promise<{ incident: SecurityIncidentItem | null; counts: SecurityIncidentCounts }> {
    const db = resolveAppDatabase(env);
    if (!db || !Number.isSafeInteger(input.id) || input.id <= 0) {
        return { incident: null, counts: emptyIncidentCounts() };
    }
    const nowSec = input.nowSec ?? Math.floor(Date.now() / 1000);
    const hasStatus = input.status !== undefined;
    const hasAssignee = input.assigneeId !== undefined;
    const hasNote = input.resolutionNote !== undefined;

    if (!hasStatus && !hasAssignee && !hasNote) {
        throw new SecurityIncidentValidationError(
            400,
            "empty_update",
            "At least one of status, assignee_id, or resolution_note must be provided.",
        );
    }

    const cleanNote = hasNote ? clampString(input.resolutionNote, 500) : undefined;

    let validatedAssignee = null as Awaited<ReturnType<typeof validateSecurityAssignee>>;
    if (input.assigneeId !== undefined && input.assigneeId !== null) {
        validatedAssignee = await validateSecurityAssignee(env, input.assigneeId, {
            waitUntil: input.waitUntil,
        });
        if (!validatedAssignee) {
            throw new SecurityIncidentValidationError(
                400,
                "invalid_assignee",
                "Assignee must be an active bot owner account.",
            );
        }
    }

    if (input.status === "open") {
        const target = alias(securityIncidents, "target");
        const other = alias(securityIncidents, "other");
        const [check] = await db
            .select({
                fingerprint: target.fingerprint,
                activeId: other.id,
            })
            .from(target)
            .leftJoin(
                other,
                and(
                    eq(other.fingerprint, target.fingerprint),
                    inArray(other.status, [...ACTIVE_STATUSES]),
                    ne(other.id, target.id),
                ),
            )
            .where(eq(target.id, input.id))
            .limit(1);

        if (!check) {
            return { incident: null, counts: emptyIncidentCounts() };
        }
        if (check.activeId !== null && check.activeId !== undefined) {
            throw new SecurityIncidentConflictError(
                `Cannot reopen incident #${input.id}: active incident #${check.activeId} already exists for the same fingerprint.`,
                {
                    fingerprint: check.fingerprint,
                    activeIncidentId: Number(check.activeId),
                },
            );
        }
    }

    const updateSet: Record<string, unknown> = {};
    if (hasStatus && input.status) {
        const isClosed = input.status === "resolved" || input.status === "dismissed";
        updateSet.status = input.status;
        updateSet.resolvedAt = isClosed ? nowSec : null;
        updateSet.resolvedBy = isClosed ? clampString(input.actor, 96) : null;
    }
    if (hasAssignee) {
        updateSet.assigneeId = validatedAssignee ? validatedAssignee.id : null;
    }
    if (hasNote) {
        if (cleanNote !== null) {
            updateSet.resolutionNote = cleanNote;
        } else if (!hasStatus) {
            updateSet.resolutionNote = null;
        }
    }

    let updated: SecurityIncidentDbRow | undefined;
    try {
        const [row] = await db
            .update(securityIncidents)
            .set(updateSet)
            .where(eq(securityIncidents.id, input.id))
            .returning();
        updated = row;
    } catch (err) {
        if (isUniqueConstraintError(err)) {
            throw new SecurityIncidentConflictError(
                `Cannot reopen incident #${input.id}: another active incident with the same fingerprint already exists.`,
            );
        }
        throw err;
    }

    if (!updated) {
        return { incident: null, counts: emptyIncidentCounts() };
    }
    invalidateSecuritySnapshotCache();

    const summaryParts: string[] = [];
    if (hasStatus && input.status) {
        summaryParts.push(`marked as ${input.status}`);
    }
    if (hasAssignee) {
        summaryParts.push(
            validatedAssignee ? `assigned to ${validatedAssignee.name}` : "unassigned",
        );
    }
    if (hasNote && !hasStatus && !hasAssignee) {
        summaryParts.push(cleanNote ? "resolution note updated" : "resolution note cleared");
    }

    const metadata: Record<string, unknown> = {};
    if (hasStatus && input.status) {
        metadata.status = input.status;
    }
    if (hasAssignee) {
        metadata.assignee_id = validatedAssignee ? validatedAssignee.id : null;
    }
    if (cleanNote) {
        metadata.note = cleanNote;
    }

    const eventQuery = buildInsertEventQuery(db, {
        occurredAtSec: nowSec,
        source: input.source ?? "admin_api",
        eventType: hasStatus ? "incident_status_updated" : "incident_updated",
        severity: "info",
        actorId: input.actor,
        summary: `Incident #${input.id} ${summaryParts.join(", ") || "updated"}`,
        metadata,
        incidentId: input.id,
    });
    const [insertedEvents, countRows] = await db.batch([eventQuery, buildIncidentCountsQuery(db)]);
    await syncSecurityEventSearchRows(db, insertedEvents);

    const resolvedAssignee = hasAssignee
        ? validatedAssignee
        : updated.assigneeId
          ? await validateSecurityAssignee(env, updated.assigneeId, {
                waitUntil: input.waitUntil,
            })
          : null;
    const assigneeMap = resolvedAssignee
        ? new Map([[resolvedAssignee.id, resolvedAssignee]])
        : undefined;

    return {
        incident: mapIncidentRow(updated, assigneeMap),
        counts: aggregateCounts(countRows),
    };
}

export async function updateSecurityIncidentStatus(
    env: EnvRecord,
    id: number,
    status: SecurityIncidentStatus,
    actor: string,
    note?: string,
    nowSec = Math.floor(Date.now() / 1000),
): Promise<{ incident: SecurityIncidentItem | null; counts: SecurityIncidentCounts }> {
    return updateSecurityIncident(env, {
        id,
        status,
        ...(note !== undefined ? { resolutionNote: note } : {}),
        actor,
        nowSec,
    });
}
