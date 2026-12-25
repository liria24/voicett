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
import { executeDrizzleBatch, isUniqueConstraintError, resolveAppDatabase } from "../d1";
import type { EnvRecord } from "../env";
import { scheduleWaitUntil } from "../runtime-env";
import {
    compareSeverity,
    readAlertMinSeverity,
    sendDiscordSecurityAlert,
    shouldNotifyIncident,
} from "../security-notifier";
import type { FetchLike } from "../voicett/transport";
import {
    aggregateCounts,
    buildInsertEventQuery,
    clampString,
    emptyIncidentCounts,
    mapIncidentRow,
    normalizeIncidentSeverity,
    serializeBoundedJson,
    toIso,
} from "./config-mappers";
import { invalidateSecuritySnapshotCache, SecurityIncidentConflictError } from "./types";
import type {
    ReportEventMeta,
    SecurityEventInput,
    SecurityIncidentDbRow,
    SecurityIncidentInput,
} from "./types";

const ACTIVE_STATUSES = ["open", "acknowledged"] as const;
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
        await buildInsertEventQuery(db, input);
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
            const prevSev = normalizeIncidentSeverity(existing.severity);
            const nextSev = compareSeverity(input.severity, prevSev) > 0 ? input.severity : prevSev;
            escalated = compareSeverity(nextSev, prevSev) > 0;

            const [updated] = await db
                .update(securityIncidents)
                .set({
                    severity: nextSev,
                    // On severity escalation, reopen acknowledged incidents and clear lastNotifiedAt
                    // so a transient webhook failure or tick cap never permanently drops the escalation alert.
                    ...(escalated ? { status: "open", lastNotifiedAt: null } : {}),
                    title,
                    description,
                    evidenceJson: sql`COALESCE(${evidenceJson}, ${securityIncidents.evidenceJson})`,
                    occurrenceCount: sql`${securityIncidents.occurrenceCount} + 1`,
                    lastSeenAt: nowSec,
                })
                .where(eq(securityIncidents.id, existing.id))
                .returning();
            row = updated;
        } else {
            const [falsePositive] = await db
                .select()
                .from(securityIncidents)
                .where(
                    and(
                        fingerprintMatchCondition(candidateFingerprints),
                        eq(securityIncidents.status, "false_positive"),
                    ),
                )
                .orderBy(desc(securityIncidents.resolvedAt), desc(securityIncidents.id))
                .limit(1);

            if (falsePositive) {
                const isPermanent =
                    isPermanentSuppressionFingerprint(fingerprint) ||
                    isPermanentSuppressionFingerprint(falsePositive.fingerprint);
                // Anchor the 24h window to resolvedAt (or immutable firstSeenAt if resolvedAt is NULL)
                // so bumping lastSeenAt never slides the mute window forward indefinitely.
                const suppressedAtSec = Number(
                    falsePositive.resolvedAt ?? falsePositive.firstSeenAt,
                );
                const escalatedBeyondFp =
                    compareSeverity(
                        input.severity,
                        normalizeIncidentSeverity(falsePositive.severity),
                    ) > 0;
                const withinTemporaryWindow =
                    !escalatedBeyondFp &&
                    nowSec - suppressedAtSec < TEMPORARY_FP_SUPPRESSION_SECONDS;

                if (isPermanent) {
                    // Permanent entity suppressions (e.g. dismissed CVEs) short-circuit with zero
                    // D1 writes so 30m polling neither burns writes nor floats muted rows in lists.
                    return {
                        incident: mapIncidentRow(falsePositive),
                        created: false,
                        notified: false,
                        escalated: false,
                        suppressed: true,
                    };
                }

                if (withinTemporaryWindow) {
                    const [updatedFp] = await db
                        .update(securityIncidents)
                        .set({
                            occurrenceCount: sql`${securityIncidents.occurrenceCount} + 1`,
                            lastSeenAt: nowSec,
                        })
                        .where(
                            and(
                                eq(securityIncidents.id, falsePositive.id),
                                eq(securityIncidents.status, "false_positive"),
                            ),
                        )
                        .returning();
                    if (updatedFp) {
                        invalidateSecuritySnapshotCache();
                        return {
                            incident: mapIncidentRow(updatedFp),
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
                    const prevSev = normalizeIncidentSeverity(raced.severity);
                    const nextSev =
                        compareSeverity(input.severity, prevSev) > 0 ? input.severity : prevSev;
                    escalated = compareSeverity(nextSev, prevSev) > 0;
                    const [updated] = await db
                        .update(securityIncidents)
                        .set({
                            severity: nextSev,
                            ...(escalated ? { status: "open", lastNotifiedAt: null } : {}),
                            title,
                            description,
                            evidenceJson: sql`COALESCE(${evidenceJson}, ${securityIncidents.evidenceJson})`,
                            occurrenceCount: sql`${securityIncidents.occurrenceCount} + 1`,
                            lastSeenAt: nowSec,
                        })
                        .where(eq(securityIncidents.id, raced.id))
                        .returning();
                    row = updated;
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

        const item = mapIncidentRow(row);
        let notified = false;
        if (input.notify !== false) {
            const minSeverity = readAlertMinSeverity(env);
            const shouldSend = shouldNotifyIncident({
                severity: item.severity,
                minSeverity,
                lastNotifiedAtSec: row.lastNotifiedAt ? Number(row.lastNotifiedAt) : null,
                nowSec,
                escalated,
                status: item.status,
                category: item.category,
                fingerprint: item.fingerprint,
            });
            if (shouldSend) {
                const res = await sendDiscordSecurityAlert(env, item, {
                    fetchImpl: input.fetchImpl,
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
        await executeDrizzleBatch(db, eventQueries);

        const firstNotified = resolvedRows.find((r) => Boolean(r.lastNotifiedAt));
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
    const db = resolveAppDatabase(env);
    if (!db || !Number.isSafeInteger(id) || id <= 0) {
        return { incident: null, counts: emptyIncidentCounts() };
    }
    const resolvedAt = status === "resolved" || status === "false_positive" ? nowSec : null;
    const resolvedBy = resolvedAt ? clampString(actor, 96) : null;
    const cleanNote = clampString(note, 500);

    if (status === "open" || status === "acknowledged") {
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
            .where(eq(target.id, id))
            .limit(1);

        if (!check) {
            return { incident: null, counts: emptyIncidentCounts() };
        }
        if (check.activeId !== null && check.activeId !== undefined) {
            throw new SecurityIncidentConflictError(
                `Cannot reopen incident #${id}: active incident #${check.activeId} already exists for the same fingerprint.`,
                {
                    fingerprint: check.fingerprint,
                    activeIncidentId: Number(check.activeId),
                },
            );
        }
    }

    let updated: SecurityIncidentDbRow | undefined;
    try {
        const [row] = await db
            .update(securityIncidents)
            .set({
                status,
                resolvedAt,
                resolvedBy,
                resolutionNote: sql`COALESCE(${cleanNote}, ${securityIncidents.resolutionNote})`,
            })
            .where(eq(securityIncidents.id, id))
            .returning();
        updated = row;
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

    const eventQuery = buildInsertEventQuery(db, {
        occurredAtSec: nowSec,
        source: "admin_api",
        eventType: "incident_status_updated",
        severity: "info",
        actorId: actor,
        summary: `Incident #${id} marked as ${status}`,
        metadata: cleanNote ? { status, note: cleanNote } : { status },
        incidentId: id,
    });
    const countsQuery = db
        .select({
            status: securityIncidents.status,
            severity: securityIncidents.severity,
            cnt: sql<number>`COUNT(*)`.as("cnt"),
        })
        .from(securityIncidents)
        .groupBy(securityIncidents.status, securityIncidents.severity);

    const [, countRows] = await db.batch([eventQuery, countsQuery]);

    return {
        incident: mapIncidentRow(updated),
        counts: aggregateCounts(countRows),
    };
}
