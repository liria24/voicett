import type { H3Event } from "vite-hub/server";
import type {
    AdminSecuritySnapshot,
    AdminSecuritySummaryResponse,
    GoAdminSecurityResponse,
    SecurityEventItem,
    SecurityEventSeverity,
    SecurityEventSource,
    SecurityIncidentCategory,
    SecurityIncidentCounts,
    SecurityIncidentItem,
    SecurityIncidentSeverity,
    SecurityIncidentStatus,
    SecurityIncidentStatusFilter,
    SecurityKnownOriginItem,
    SecurityMonitorHealth,
    SecurityOriginKind,
} from "../../shared/types/security";
import { type EnvRecord, isRecord, readEnvCsv, readEnvString } from "./env";
import { scheduleWaitUntil } from "./runtime-env";
import {
    compareSeverity,
    readAlertMinSeverity,
    readSecurityWebhookUrl,
    sendDiscordSecurityAlert,
    shouldNotifyIncident,
} from "./security-notifier";
import { type RequestNetworkInfo, sanitizeBoundedText } from "./security-request";
import {
    type D1DatabaseLike,
    type D1PreparedStatementLike,
    readD1Database,
} from "./uptime-monitor";
import {
    type FetchLike,
    fetchVoicettSecurity,
    VoicettApiError,
} from "./voicett-client";

const EVENT_RETENTION_SECONDS = 30 * 86400;
const RESOLVED_INCIDENT_RETENTION_SECONDS = 180 * 86400;
const UNTRUSTED_ORIGIN_RETENTION_SECONDS = 180 * 86400;
const MAX_JSON_BYTES = 2048;

export class SecurityIncidentConflictError extends Error {
    readonly code = "active_incident_exists";
    readonly fingerprint?: string;
    readonly activeIncidentId?: number;

    constructor(message: string, options?: { fingerprint?: string; activeIncidentId?: number }) {
        super(message);
        this.name = "SecurityIncidentConflictError";
        this.fingerprint = options?.fingerprint;
        this.activeIncidentId = options?.activeIncidentId;
    }
}

export function isUniqueConstraintError(err: unknown): boolean {
    const message =
        err instanceof Error
            ? `${err.name}: ${err.message}`
            : typeof err === "string"
              ? err
              : String(err ?? "");
    return /unique constraint|sqlite_constraint_unique/i.test(message);
}
const DEFAULT_RAILWAY_MONTHLY_USD_THRESHOLD = 15;
const DEFAULT_RAILWAY_MEMORY_PRESSURE_MIB = 768;
const SNAPSHOT_CACHE_TTL_MS = 15_000;
const SUMMARY_SNAPSHOT_CACHE_TTL_MS = 30_000;
const MAX_SNAPSHOT_CACHE_ENTRIES = 16;

interface CachedSecuritySnapshotEntry {
    snapshot: AdminSecuritySnapshot;
    expiresAtMs: number;
}

const securitySnapshotCache = new Map<string, CachedSecuritySnapshotEntry>();

export function invalidateSecuritySnapshotCache(): void {
    securitySnapshotCache.clear();
}

export function resetSecuritySnapshotCacheForTest(): void {
    securitySnapshotCache.clear();
}

export interface SecurityEventInput {
    occurredAtSec?: number;
    source: SecurityEventSource;
    eventType: string;
    severity: SecurityEventSeverity;
    actorId?: string;
    ipAddress?: string;
    country?: string;
    asn?: string;
    userAgent?: string;
    path?: string;
    summary: string;
    metadata?: Record<string, unknown>;
    incidentId?: number;
}

export interface SecurityIncidentInput {
    fingerprint: string;
    category: SecurityIncidentCategory;
    severity: SecurityIncidentSeverity;
    title: string;
    description: string;
    evidence?: Record<string, unknown>;
    nowSec?: number;
    notify?: boolean;
    fetchImpl?: FetchLike;
}

export interface ReportEventMeta {
    source: SecurityEventSource;
    eventType: string;
    actorId?: string;
    path?: string;
    summary?: string;
    metadata?: Record<string, unknown>;
    net?: RequestNetworkInfo;
}

interface SecurityEventDbRow {
    id: number;
    occurred_at: number;
    source: string;
    event_type: string;
    severity: string;
    actor_id: string | null;
    ip_address: string | null;
    country: string | null;
    asn: string | null;
    user_agent: string | null;
    path: string | null;
    summary: string;
    metadata_json: string | null;
    incident_id: number | null;
}

interface SecurityIncidentDbRow {
    id: number;
    fingerprint: string;
    category: string;
    severity: string;
    status: string;
    title: string;
    description: string;
    evidence_json: string | null;
    occurrence_count: number;
    first_seen_at: number;
    last_seen_at: number;
    last_notified_at: number | null;
    resolved_at: number | null;
    resolved_by: string | null;
    resolution_note: string | null;
}

interface KnownOriginDbRow {
    kind: string;
    value: string;
    label: string | null;
    first_seen_at: number;
    last_seen_at: number;
    seen_count: number;
    trusted: number;
}

export interface SecurityMonitorStateRow {
    baseline_initialized: number;
    last_session_created_at_ms: number;
    last_oauth_client_created_at_ms: number;
    last_go_poll_at: number;
    last_go_boot_id: string | null;
    last_go_counters_json: string | null;
    last_infra_check_at: number;
    last_sc_check_at: number;
    last_feedback_scan_id: number;
    consecutive_down_minutes: number;
    consecutive_disconnected_minutes: number;
}

interface CountRow {
    status: string;
    severity: string;
    cnt: number;
}

function toIso(unixSec: number): string {
    return new Date(unixSec * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
}

function clampString(raw: string | undefined, maxLen: number): string | null {
    return sanitizeBoundedText(raw, maxLen, true) ?? null;
}

function serializeBoundedJson(data: Record<string, unknown> | undefined): string | null {
    if (!data || Object.keys(data).length === 0) {
        return null;
    }
    try {
        const raw = JSON.stringify(data);
        if (raw.length <= MAX_JSON_BYTES) {
            return raw;
        }
        return JSON.stringify({ truncated: true, preview: raw.slice(0, MAX_JSON_BYTES - 48) });
    } catch {
        return null;
    }
}

function parseJsonRecord(raw: string | null): Record<string, unknown> | undefined {
    if (!raw) {
        return undefined;
    }
    try {
        const parsed: unknown = JSON.parse(raw);
        return isRecord(parsed) ? parsed : undefined;
    } catch {
        return undefined;
    }
}

function normalizeIncidentSeverity(raw: string): SecurityIncidentSeverity {
    if (raw === "critical" || raw === "high" || raw === "medium" || raw === "low") {
        return raw;
    }
    return "medium";
}

function normalizeSeverity(raw: string): SecurityEventSeverity {
    if (raw === "info" || raw === "low" || raw === "medium" || raw === "high" || raw === "critical") {
        return raw;
    }
    return "info";
}

function normalizeStatus(raw: string): SecurityIncidentStatus {
    if (raw === "open" || raw === "acknowledged" || raw === "resolved" || raw === "false_positive") {
        return raw;
    }
    return "open";
}

export function normalizeSecurityStatusFilter(
    raw: string | undefined,
): SecurityIncidentStatusFilter {
    switch ((raw ?? "").trim().toLowerCase()) {
        case "open":
            return "open";
        case "acknowledged":
            return "acknowledged";
        case "resolved":
            return "resolved";
        case "false_positive":
            return "false_positive";
        case "all":
            return "all";
        default:
            return "active";
    }
}

export function readRailwayMonthlyThreshold(env: EnvRecord): number {
    const raw = readEnvString(env, "SECURITY_RAILWAY_MONTHLY_USD_THRESHOLD");
    if (raw) {
        const parsed = Number(raw);
        if (Number.isFinite(parsed) && parsed > 0) {
            return parsed;
        }
    }
    return DEFAULT_RAILWAY_MONTHLY_USD_THRESHOLD;
}

export function readRailwayMemoryPressureMiB(env: EnvRecord): number {
    const raw = readEnvString(env, "SECURITY_RAILWAY_MEMORY_PRESSURE_MIB");
    if (raw) {
        const parsed = Number(raw);
        if (Number.isFinite(parsed) && parsed >= 128 && parsed <= 8192) {
            return Math.round(parsed);
        }
    }
    return DEFAULT_RAILWAY_MEMORY_PRESSURE_MIB;
}

export function readAllowedCountries(env: EnvRecord): string[] {
    return Array.from(
        new Set(
            readEnvCsv(env, "SECURITY_ALLOWED_COUNTRIES")
                .map((c) => c.toUpperCase())
                .filter((c) => /^[A-Z]{2}$/.test(c)),
        ),
    );
}

export function emptyMonitorState(): SecurityMonitorStateRow {
    return {
        baseline_initialized: 0,
        last_session_created_at_ms: 0,
        last_oauth_client_created_at_ms: 0,
        last_go_poll_at: 0,
        last_go_boot_id: null,
        last_go_counters_json: null,
        last_infra_check_at: 0,
        last_sc_check_at: 0,
        last_feedback_scan_id: 0,
        consecutive_down_minutes: 0,
        consecutive_disconnected_minutes: 0,
    };
}

export function emptyIncidentCounts(): SecurityIncidentCounts {
    return {
        open_critical: 0,
        open_high: 0,
        open_medium: 0,
        open_low: 0,
        open_total: 0,
        acknowledged_total: 0,
        resolved_total: 0,
        false_positive_total: 0,
    };
}

function aggregateCounts(rows: readonly CountRow[]): SecurityIncidentCounts {
    const counts = emptyIncidentCounts();
    for (const row of rows) {
        const cnt = Number(row.cnt ?? 0);
        if (row.status === "open") {
            counts.open_total += cnt;
            if (row.severity === "critical") counts.open_critical += cnt;
            else if (row.severity === "high") counts.open_high += cnt;
            else if (row.severity === "medium") counts.open_medium += cnt;
            else if (row.severity === "low") counts.open_low += cnt;
        } else if (row.status === "acknowledged") {
            counts.acknowledged_total += cnt;
        } else if (row.status === "resolved") {
            counts.resolved_total += cnt;
        } else if (row.status === "false_positive") {
            counts.false_positive_total += cnt;
        }
    }
    return counts;
}

function mapIncidentRow(row: SecurityIncidentDbRow): SecurityIncidentItem {
    return {
        id: Number(row.id),
        fingerprint: row.fingerprint,
        category: row.category as SecurityIncidentCategory,
        severity: normalizeIncidentSeverity(row.severity),
        status: normalizeStatus(row.status),
        title: row.title,
        description: row.description,
        evidence: parseJsonRecord(row.evidence_json),
        occurrence_count: Number(row.occurrence_count ?? 1),
        first_seen_at: toIso(Number(row.first_seen_at)),
        last_seen_at: toIso(Number(row.last_seen_at)),
        ...(row.last_notified_at ? { last_notified_at: toIso(Number(row.last_notified_at)) } : {}),
        ...(row.resolved_at ? { resolved_at: toIso(Number(row.resolved_at)) } : {}),
        ...(row.resolved_by ? { resolved_by: row.resolved_by } : {}),
        ...(row.resolution_note ? { resolution_note: row.resolution_note } : {}),
    };
}

function mapEventRow(row: SecurityEventDbRow): SecurityEventItem {
    return {
        id: Number(row.id),
        occurred_at: toIso(Number(row.occurred_at)),
        source: row.source as SecurityEventSource,
        event_type: row.event_type,
        severity: normalizeSeverity(row.severity),
        ...(row.actor_id ? { actor_id: row.actor_id } : {}),
        ...(row.ip_address ? { ip_address: row.ip_address } : {}),
        ...(row.country ? { country: row.country } : {}),
        ...(row.asn ? { asn: row.asn } : {}),
        ...(row.user_agent ? { user_agent: row.user_agent } : {}),
        ...(row.path ? { path: row.path } : {}),
        summary: row.summary,
        metadata: parseJsonRecord(row.metadata_json),
        ...(row.incident_id ? { incident_id: Number(row.incident_id) } : {}),
    };
}

function mapOriginRow(row: KnownOriginDbRow): SecurityKnownOriginItem {
    return {
        kind: row.kind as SecurityOriginKind,
        value: row.value,
        ...(row.label ? { label: row.label } : {}),
        first_seen_at: toIso(Number(row.first_seen_at)),
        last_seen_at: toIso(Number(row.last_seen_at)),
        seen_count: Number(row.seen_count ?? 1),
        trusted: Number(row.trusted ?? 0) === 1,
    };
}

function buildInsertEventStmt(
    db: D1DatabaseLike,
    input: SecurityEventInput,
): D1PreparedStatementLike {
    const occurredAt = input.occurredAtSec ?? Math.floor(Date.now() / 1000);
    return db
        .prepare(
            `INSERT INTO security_events (
                occurred_at, source, event_type, severity,
                actor_id, ip_address, country, asn, user_agent, path,
                summary, metadata_json, incident_id
            ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
        )
        .bind(
            occurredAt,
            input.source,
            clampString(input.eventType, 64) ?? "unknown",
            input.severity,
            clampString(input.actorId, 96),
            clampString(input.ipAddress, 64),
            clampString(input.country, 8),
            clampString(input.asn, 80),
            clampString(input.userAgent, 200),
            clampString(input.path, 160),
            clampString(input.summary, 300) ?? "Security event",
            serializeBoundedJson(input.metadata),
            input.incidentId ?? null,
        );
}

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
        if (typeof db.batch === "function") {
            await db.batch(eventStmts);
        } else {
            for (const stmt of eventStmts) {
                await stmt.run();
            }
        }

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

export async function readSecurityMonitorState(
    db: D1DatabaseLike,
): Promise<SecurityMonitorStateRow> {
    const fallback = emptyMonitorState();
    try {
        const row = await db
            .prepare(`SELECT * FROM security_monitor_state WHERE id = 1`)
            .first<SecurityMonitorStateRow>();
        return normalizeMonitorStateRow(row, fallback);
    } catch {
        return fallback;
    }
}

function normalizeMonitorStateRow(
    row: SecurityMonitorStateRow | null | undefined,
    fallback: SecurityMonitorStateRow,
): SecurityMonitorStateRow {
    if (!row) {
        return fallback;
    }
    return {
        baseline_initialized: Number(row.baseline_initialized ?? 0),
        last_session_created_at_ms: Number(row.last_session_created_at_ms ?? 0),
        last_oauth_client_created_at_ms: Number(row.last_oauth_client_created_at_ms ?? 0),
        last_go_poll_at: Number(row.last_go_poll_at ?? 0),
        last_go_boot_id: row.last_go_boot_id ?? null,
        last_go_counters_json: row.last_go_counters_json ?? null,
        last_infra_check_at: Number(row.last_infra_check_at ?? 0),
        last_sc_check_at: Number(row.last_sc_check_at ?? 0),
        last_feedback_scan_id: Number(row.last_feedback_scan_id ?? 0),
        consecutive_down_minutes: Number(row.consecutive_down_minutes ?? 0),
        consecutive_disconnected_minutes: Number(row.consecutive_disconnected_minutes ?? 0),
    };
}

export async function writeSecurityMonitorState(
    db: D1DatabaseLike,
    state: SecurityMonitorStateRow,
): Promise<void> {
    await db
        .prepare(
            `INSERT INTO security_monitor_state (
                id, baseline_initialized, last_session_created_at_ms,
                last_oauth_client_created_at_ms,
                last_go_poll_at, last_go_boot_id, last_go_counters_json,
                last_infra_check_at, last_sc_check_at, last_feedback_scan_id,
                consecutive_down_minutes, consecutive_disconnected_minutes
            ) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(id) DO UPDATE SET
                baseline_initialized = excluded.baseline_initialized,
                last_session_created_at_ms = excluded.last_session_created_at_ms,
                last_oauth_client_created_at_ms = excluded.last_oauth_client_created_at_ms,
                last_go_poll_at = excluded.last_go_poll_at,
                last_go_boot_id = excluded.last_go_boot_id,
                last_go_counters_json = excluded.last_go_counters_json,
                last_infra_check_at = excluded.last_infra_check_at,
                last_sc_check_at = excluded.last_sc_check_at,
                last_feedback_scan_id = excluded.last_feedback_scan_id,
                consecutive_down_minutes = excluded.consecutive_down_minutes,
                consecutive_disconnected_minutes = excluded.consecutive_disconnected_minutes`,
        )
        .bind(
            state.baseline_initialized,
            state.last_session_created_at_ms,
            state.last_oauth_client_created_at_ms,
            state.last_go_poll_at,
            state.last_go_boot_id,
            state.last_go_counters_json,
            state.last_infra_check_at,
            state.last_sc_check_at,
            state.last_feedback_scan_id,
            state.consecutive_down_minutes,
            state.consecutive_disconnected_minutes,
        )
        .run();
}

export interface ObserveKnownOriginOptions {
    label?: string;
    trusted?: boolean;
    seedIfEmpty?: boolean;
    nowSec?: number;
}

export interface ObservedKnownOriginResult {
    isNew: boolean;
    trusted: boolean;
    seededBaseline: boolean;
}

export interface BatchOriginObservationInput {
    kind: SecurityOriginKind;
    value: string;
    label?: string;
    trusted?: boolean;
    seedIfEmpty?: boolean;
    nowSec?: number;
}

export function knownOriginBatchKey(kind: SecurityOriginKind, rawValue: string): string | null {
    const clean = clampString(rawValue, 160);
    return clean ? `${kind}\0${clean}` : null;
}

function buildObserveKnownOriginStmt(
    db: D1DatabaseLike,
    kind: SecurityOriginKind,
    cleanValue: string,
    options?: ObserveKnownOriginOptions,
): D1PreparedStatementLike {
    const nowSec = options?.nowSec ?? Math.floor(Date.now() / 1000);
    const label = clampString(options?.label, 120);
    const trustedVal = options?.trusted ? 1 : 0;
    const seedIfEmptyVal = options?.seedIfEmpty ? 1 : 0;

    return db
        .prepare(
            `INSERT INTO security_known_origins (
                kind, value, label, first_seen_at, last_seen_at, seen_count, trusted
            ) VALUES (
                ?, ?, ?, ?, ?, 1,
                CASE
                    WHEN ? = 1 THEN 1
                    WHEN ? = 1 AND NOT EXISTS (
                        SELECT 1 FROM security_known_origins WHERE kind = ? LIMIT 1
                    ) THEN 1
                    ELSE 0
                END
            )
            ON CONFLICT(kind, value) DO UPDATE SET
                last_seen_at = excluded.last_seen_at,
                seen_count = security_known_origins.seen_count + 1,
                label = COALESCE(excluded.label, security_known_origins.label),
                trusted = MAX(security_known_origins.trusted, excluded.trusted)
            RETURNING seen_count, trusted`,
        )
        .bind(kind, cleanValue, label, nowSec, nowSec, trustedVal, seedIfEmptyVal, kind);
}

/**
 * Atomic 1-round-trip origin observation using INSERT ... ON CONFLICT DO UPDATE RETURNING.
 * When `seedIfEmpty` is true and no rows exist yet for `kind`, the first observed value is
 * seeded as `trusted = 1` baseline (preventing false account-takeover alerts on first sign-in).
 */
export async function observeKnownOrigin(
    db: D1DatabaseLike,
    kind: SecurityOriginKind,
    rawValue: string,
    options?: ObserveKnownOriginOptions,
): Promise<ObservedKnownOriginResult> {
    const value = clampString(rawValue, 160);
    if (!value) {
        return { isNew: false, trusted: false, seededBaseline: false };
    }
    const trustedVal = options?.trusted ? 1 : 0;

    try {
        const row = await buildObserveKnownOriginStmt(db, kind, value, options).first<{
            seen_count: number;
            trusted: number;
        }>();

        if (!row) {
            return { isNew: false, trusted: trustedVal === 1, seededBaseline: false };
        }
        const isNew = Number(row.seen_count) === 1;
        const trusted = Number(row.trusted) === 1;
        const seededBaseline = Boolean(options?.seedIfEmpty && !options?.trusted && isNew && trusted);
        return { isNew, trusted, seededBaseline };
    } catch {
        return { isNew: false, trusted: false, seededBaseline: false };
    }
}

/**
 * Deduplicates and executes multiple origin observations in a single D1 `db.batch()` round-trip.
 */
export async function observeKnownOriginsBatch(
    db: D1DatabaseLike,
    items: readonly BatchOriginObservationInput[],
): Promise<Map<string, ObservedKnownOriginResult>> {
    const results = new Map<string, ObservedKnownOriginResult>();
    if (items.length === 0) {
        return results;
    }

    const deduped = new Map<
        string,
        {
            kind: SecurityOriginKind;
            value: string;
            label?: string;
            trusted: boolean;
            seedIfEmpty: boolean;
            nowSec?: number;
        }
    >();

    for (const item of items) {
        const cleanValue = clampString(item.value, 160);
        if (!cleanValue) {
            continue;
        }
        const key = `${item.kind}\0${cleanValue}`;
        const prev = deduped.get(key);
        if (prev) {
            prev.trusted = prev.trusted || Boolean(item.trusted);
            prev.seedIfEmpty = prev.seedIfEmpty || Boolean(item.seedIfEmpty);
            if (!prev.label && item.label) {
                prev.label = item.label;
            }
        } else {
            deduped.set(key, {
                kind: item.kind,
                value: cleanValue,
                label: item.label,
                trusted: Boolean(item.trusted),
                seedIfEmpty: Boolean(item.seedIfEmpty),
                nowSec: item.nowSec,
            });
        }
    }

    const entries = Array.from(deduped.entries());
    if (entries.length === 0) {
        return results;
    }

    const stmts = entries.map(([, entry]) =>
        buildObserveKnownOriginStmt(db, entry.kind, entry.value, {
            label: entry.label,
            trusted: entry.trusted,
            seedIfEmpty: entry.seedIfEmpty,
            nowSec: entry.nowSec,
        }),
    );

    try {
        if (typeof db.batch === "function") {
            const batchRes = await db.batch<{ seen_count: number; trusted: number }>(stmts);
            for (let i = 0; i < entries.length; i++) {
                const entryPair = entries[i];
                if (!entryPair) {
                    continue;
                }
                const [key, entry] = entryPair;
                const row = batchRes[i]?.results?.[0];
                if (!row) {
                    results.set(key, {
                        isNew: false,
                        trusted: entry.trusted,
                        seededBaseline: false,
                    });
                    continue;
                }
                const isNew = Number(row.seen_count) === 1;
                const trusted = Number(row.trusted) === 1;
                const seededBaseline = Boolean(entry.seedIfEmpty && !entry.trusted && isNew && trusted);
                results.set(key, { isNew, trusted, seededBaseline });
            }
            return results;
        }

        for (let i = 0; i < entries.length; i++) {
            const entryPair = entries[i];
            const stmt = stmts[i];
            if (!entryPair || !stmt) {
                continue;
            }
            const [key, entry] = entryPair;
            const row = await stmt.first<{ seen_count: number; trusted: number }>();
            if (!row) {
                results.set(key, { isNew: false, trusted: entry.trusted, seededBaseline: false });
                continue;
            }
            const isNew = Number(row.seen_count) === 1;
            const trusted = Number(row.trusted) === 1;
            const seededBaseline = Boolean(entry.seedIfEmpty && !entry.trusted && isNew && trusted);
            results.set(key, { isNew, trusted, seededBaseline });
        }
    } catch {
        // Degrade gracefully when security tables are not yet migrated.
    }
    return results;
}

/**
 * Records an owner Discord sign-in event and evaluates country/ASN anomalies.
 * Because Better Auth's `session` table has no country/ASN columns, the first observed
 * `owner_country` and `owner_asn` rows are seeded as `trusted: true` baseline even after
 * the periodic cron has set `baseline_initialized = 1`.
 */
export async function recordOwnerSignInSecurity(
    env: EnvRecord,
    params: {
        discordId: string;
        net: RequestNetworkInfo;
        nowSec?: number;
        fetchImpl?: FetchLike;
    },
): Promise<{
    countryObs: ObservedKnownOriginResult | null;
    asnObs: ObservedKnownOriginResult | null;
    incidentTriggered: boolean;
}> {
    const { discordId, net, nowSec, fetchImpl } = params;

    await recordSecurityEvent(env, {
        occurredAtSec: nowSec,
        source: "auth",
        eventType: "owner_login_success",
        severity: "info",
        actorId: discordId,
        ipAddress: net.ipAddress,
        country: net.country,
        asn: net.asn,
        userAgent: net.userAgent,
        path: net.path,
        summary: `Bot owner ${discordId} signed in${net.country ? ` from ${net.country}` : ""}`,
    });

    const allowedCountries = readAllowedCountries(env);
    if (allowedCountries.length > 0 && net.country && !allowedCountries.includes(net.country)) {
        await reportSecurityIncident(
            env,
            {
                fingerprint: `auth:disallowed_country:${discordId}:${net.country}`,
                category: "account_takeover",
                severity: "high",
                title: `Owner login from disallowed country (${net.country})`,
                description: `Discord owner ${discordId} completed sign-in from ${net.country} (allowed: ${allowedCountries.join(", ")}).`,
                evidence: {
                    discord_id: discordId,
                    ip: net.ipAddress,
                    country: net.country,
                    asn: net.asn,
                    user_agent: net.userAgent,
                },
                nowSec,
                fetchImpl,
            },
            {
                source: "auth",
                eventType: "owner_disallowed_country",
                actorId: discordId,
                net,
                summary: `Owner login from disallowed country ${net.country}`,
            },
        );
        return { countryObs: null, asnObs: null, incidentTriggered: true };
    }

    const db = readD1Database(env);
    if (!db) {
        return { countryObs: null, asnObs: null, incidentTriggered: false };
    }

    const state = await readSecurityMonitorState(db);
    const isBootstrap = state.baseline_initialized === 0;
    const [countryObs, asnObs] = await Promise.all([
        net.country
            ? observeKnownOrigin(db, "owner_country", net.country, {
                  trusted: isBootstrap,
                  seedIfEmpty: true,
                  nowSec,
              })
            : Promise.resolve(null),
        net.asn
            ? observeKnownOrigin(db, "owner_asn", net.asn, {
                  trusted: isBootstrap,
                  seedIfEmpty: true,
                  nowSec,
              })
            : Promise.resolve(null),
    ]);

    const countryAlert = countryObs !== null && countryObs.isNew && !countryObs.trusted;
    const asnAlert = asnObs !== null && asnObs.isNew && !asnObs.trusted;

    if (state.baseline_initialized === 1 && (countryAlert || asnAlert)) {
        await upsertSecurityIncident(env, {
            fingerprint: countryAlert
                ? `auth:new_country:${discordId}:${net.country}`
                : `auth:new_asn:${discordId}:${net.asn}`,
            category: "account_takeover",
            severity: countryAlert ? "high" : "medium",
            title: countryAlert
                ? `Owner login from previously unseen country (${net.country})`
                : `Owner login from previously unseen ASN (${net.asn})`,
            description: `Discord owner ${discordId} signed in from an unrecognized network origin.`,
            evidence: {
                discord_id: discordId,
                ip: net.ipAddress,
                country: net.country,
                asn: net.asn,
                user_agent: net.userAgent,
            },
            nowSec,
            fetchImpl,
        });
        return { countryObs, asnObs, incidentTriggered: true };
    }

    return { countryObs, asnObs, incidentTriggered: false };
}

export async function setKnownOriginTrust(
    env: EnvRecord,
    kind: SecurityOriginKind,
    value: string,
    trusted: boolean,
    label?: string,
): Promise<boolean> {
    const db = readD1Database(env);
    const cleanValue = clampString(value, 160);
    if (!db || !cleanValue) {
        return false;
    }
    const nowSec = Math.floor(Date.now() / 1000);
    const cleanLabel = clampString(label, 120);
    await db
        .prepare(
            `INSERT INTO security_known_origins (
                kind, value, label, first_seen_at, last_seen_at, seen_count, trusted
            ) VALUES (?, ?, ?, ?, ?, 1, ?)
            ON CONFLICT(kind, value) DO UPDATE SET
                trusted = excluded.trusted,
                label = COALESCE(excluded.label, security_known_origins.label),
                last_seen_at = excluded.last_seen_at`,
        )
        .bind(kind, cleanValue, cleanLabel, nowSec, nowSec, trusted ? 1 : 0)
        .run();
    invalidateSecuritySnapshotCache();
    return true;
}

export async function deleteKnownOrigin(
    env: EnvRecord,
    kind: SecurityOriginKind,
    value: string,
): Promise<boolean> {
    const db = readD1Database(env);
    const cleanValue = clampString(value, 160);
    if (!db || !cleanValue) {
        return false;
    }
    const res = await db
        .prepare(`DELETE FROM security_known_origins WHERE kind = ? AND value = ?`)
        .bind(kind, cleanValue)
        .run();
    const deleted = Number(res.meta?.changes ?? 0) > 0;
    if (deleted) {
        invalidateSecuritySnapshotCache();
    }
    return deleted;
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

function buildMonitorHealth(
    env: EnvRecord,
    state: SecurityMonitorStateRow,
): SecurityMonitorHealth {
    return {
        webhook_configured: readSecurityWebhookUrl(env) !== null,
        alert_min_severity: readAlertMinSeverity(env),
        baseline_initialized: state.baseline_initialized === 1,
        allowed_countries: readAllowedCountries(env),
        railway_monthly_usd_threshold: readRailwayMonthlyThreshold(env),
        ...(state.last_go_poll_at > 0 ? { last_go_poll_at: toIso(state.last_go_poll_at) } : {}),
        ...(state.last_infra_check_at > 0
            ? { last_infra_check_at: toIso(state.last_infra_check_at) }
            : {}),
        ...(state.last_sc_check_at > 0 ? { last_sc_check_at: toIso(state.last_sc_check_at) } : {}),
    };
}

function buildIncidentFilterQuery(
    db: D1DatabaseLike,
    filter: SecurityIncidentStatusFilter,
    limit: number,
): D1PreparedStatementLike {
    if (filter === "active") {
        return db
            .prepare(
                `SELECT * FROM security_incidents
                 WHERE status IN ('open', 'acknowledged')
                 ORDER BY CASE severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END ASC,
                          last_seen_at DESC
                 LIMIT ?`,
            )
            .bind(limit);
    }
    if (filter === "all") {
        return db
            .prepare(
                `SELECT * FROM security_incidents
                 ORDER BY last_seen_at DESC
                 LIMIT ?`,
            )
            .bind(limit);
    }
    return db
        .prepare(
            `SELECT * FROM security_incidents
             WHERE status = ?
             ORDER BY last_seen_at DESC
             LIMIT ?`,
        )
        .bind(filter, limit);
}

function emptySecuritySnapshot(
    env: EnvRecord,
    nowSec: number,
    statusFilter: SecurityIncidentStatusFilter,
    botSecurity: GoAdminSecurityResponse | null = null,
    botSecurityError?: string,
): AdminSecuritySnapshot {
    return {
        timestamp: toIso(nowSec),
        status_filter: statusFilter,
        counts: emptyIncidentCounts(),
        events_24h: 0,
        monitor: buildMonitorHealth(env, emptyMonitorState()),
        incidents: [],
        recent_events: [],
        known_origins: [],
        bot_security: botSecurity,
        ...(botSecurityError ? { bot_security_error: botSecurityError } : {}),
    };
}

export async function fetchOptionalBotSecurity(
    env: EnvRecord,
    options?: { includeBot?: boolean; refresh?: boolean },
): Promise<{ botSecurity: GoAdminSecurityResponse | null; botSecurityError?: string }> {
    if (options?.includeBot === false) {
        return { botSecurity: null };
    }
    try {
        const botSecurity = await fetchVoicettSecurity(env, { refresh: options?.refresh });
        return { botSecurity };
    } catch (err) {
        console.warn("[security-store] failed to fetch bot security", err);
        let botSecurityError = "Bot security metrics are temporarily unavailable.";
        if (err instanceof VoicettApiError) {
            if (err.status === 401 || err.status === 403) {
                botSecurityError = "Bot security endpoint rejected authentication.";
            } else if (err.status === 404) {
                botSecurityError = "Bot security endpoint is not available on this bot version.";
            } else if (err.status >= 500) {
                botSecurityError = "Bot security endpoint returned a server error.";
            } else {
                botSecurityError = "Unable to reach bot security endpoint.";
            }
        }
        return { botSecurity: null, botSecurityError };
    }
}

/**
 * Loads the security snapshot in a single D1 `db.batch()` round-trip, omitting
 * `security_events` / `security_known_origins` queries when not requested.
 */
export async function querySecuritySnapshot(
    env: EnvRecord,
    options?: {
        status?: SecurityIncidentStatusFilter;
        incidentLimit?: number;
        eventLimit?: number;
        includeEvents?: boolean;
        includeOrigins?: boolean;
        refresh?: boolean;
        botSecurity?: GoAdminSecurityResponse | null;
        botSecurityError?: string;
    },
): Promise<AdminSecuritySnapshot> {
    const nowMs = Date.now();
    const nowSec = Math.floor(nowMs / 1000);
    const statusFilter = options?.status ?? "active";
    const incidentLimit = Math.max(1, Math.min(200, Math.trunc(options?.incidentLimit ?? 100)));
    const includeEvents = options?.includeEvents !== false;
    const includeOrigins = options?.includeOrigins !== false;
    const eventLimit = Math.max(1, Math.min(200, Math.trunc(options?.eventLimit ?? 80)));

    const db = readD1Database(env);
    if (!db) {
        return emptySecuritySnapshot(
            env,
            nowSec,
            statusFilter,
            options?.botSecurity ?? null,
            options?.botSecurityError,
        );
    }

    const cacheKey = `${statusFilter}:${incidentLimit}:${includeEvents ? eventLimit : 0}:${includeOrigins ? 1 : 0}`;
    if (!options?.refresh) {
        const cached = securitySnapshotCache.get(cacheKey);
        if (cached && cached.expiresAtMs > nowMs) {
            return {
                ...cached.snapshot,
                bot_security: options?.botSecurity ?? null,
                ...(options?.botSecurityError
                    ? { bot_security_error: options.botSecurityError }
                    : {}),
            };
        }
    }

    const since24h = nowSec - 86400;
    const stmts: D1PreparedStatementLike[] = [
        db.prepare(
            `SELECT status, severity, COUNT(*) AS cnt FROM security_incidents GROUP BY status, severity`,
        ),
        db.prepare(`SELECT * FROM security_monitor_state WHERE id = 1`),
        buildIncidentFilterQuery(db, statusFilter, incidentLimit),
        db.prepare(`SELECT COUNT(*) AS cnt FROM security_events WHERE occurred_at >= ?`).bind(
            since24h,
        ),
    ];
    const eventsIdx = includeEvents ? stmts.length : -1;
    if (includeEvents) {
        stmts.push(
            db
                .prepare(`SELECT * FROM security_events ORDER BY occurred_at DESC, id DESC LIMIT ?`)
                .bind(eventLimit),
        );
    }
    const originsIdx = includeOrigins ? stmts.length : -1;
    if (includeOrigins) {
        stmts.push(
            db.prepare(
                `SELECT * FROM security_known_origins ORDER BY trusted DESC, last_seen_at DESC LIMIT 100`,
            ),
        );
    }

    try {
        let resultSets: Array<unknown[]>;
        if (typeof db.batch === "function") {
            const batchRes = await db.batch(stmts);
            resultSets = batchRes.map((r) => r?.results ?? []);
        } else {
            const allRes = await Promise.all(stmts.map((s) => s.all()));
            resultSets = allRes.map((r) => r.results ?? []);
        }

        const countRows = (resultSets[0] as CountRow[] | undefined) ?? [];
        const stateRow = (resultSets[1]?.[0] as SecurityMonitorStateRow | undefined) ?? null;
        const incidentRows = (resultSets[2] as SecurityIncidentDbRow[] | undefined) ?? [];
        const eventCountRow = (resultSets[3]?.[0] as { cnt?: number } | undefined) ?? null;
        const eventRows =
            eventsIdx >= 0 ? ((resultSets[eventsIdx] as SecurityEventDbRow[] | undefined) ?? []) : [];
        const originRows =
            originsIdx >= 0 ? ((resultSets[originsIdx] as KnownOriginDbRow[] | undefined) ?? []) : [];

        const baseSnapshot: AdminSecuritySnapshot = {
            timestamp: toIso(nowSec),
            status_filter: statusFilter,
            counts: aggregateCounts(countRows),
            events_24h: Number(eventCountRow?.cnt ?? 0),
            monitor: buildMonitorHealth(env, normalizeMonitorStateRow(stateRow, emptyMonitorState())),
            incidents: incidentRows.map(mapIncidentRow),
            recent_events: eventRows.map(mapEventRow),
            known_origins: originRows.map(mapOriginRow),
            bot_security: null,
        };

        const ttlMs =
            !includeEvents && !includeOrigins
                ? SUMMARY_SNAPSHOT_CACHE_TTL_MS
                : SNAPSHOT_CACHE_TTL_MS;
        securitySnapshotCache.delete(cacheKey);
        securitySnapshotCache.set(cacheKey, {
            snapshot: baseSnapshot,
            expiresAtMs: nowMs + ttlMs,
        });
        while (securitySnapshotCache.size > MAX_SNAPSHOT_CACHE_ENTRIES) {
            const oldest = securitySnapshotCache.keys().next().value;
            if (oldest === undefined) {
                break;
            }
            securitySnapshotCache.delete(oldest);
        }

        return {
            ...baseSnapshot,
            bot_security: options?.botSecurity ?? null,
            ...(options?.botSecurityError ? { bot_security_error: options.botSecurityError } : {}),
        };
    } catch (err) {
        console.warn("[security-store] failed to query security snapshot", err);
        return emptySecuritySnapshot(
            env,
            nowSec,
            statusFilter,
            options?.botSecurity ?? null,
            options?.botSecurityError,
        );
    }
}

export async function querySecuritySummary(
    env: EnvRecord,
    options?: {
        limit?: number;
        botSecurity?: GoAdminSecurityResponse | null;
        botSecurityError?: string;
    },
): Promise<AdminSecuritySummaryResponse> {
    const snap = await querySecuritySnapshot(env, {
        status: "active",
        incidentLimit: options?.limit ?? 10,
        includeEvents: false,
        includeOrigins: false,
        botSecurity: options?.botSecurity,
        botSecurityError: options?.botSecurityError,
    });
    return {
        timestamp: snap.timestamp,
        counts: snap.counts,
        events_24h: snap.events_24h,
        monitor: snap.monitor,
        top_open_incidents: snap.incidents,
        bot_security: snap.bot_security,
        ...(snap.bot_security_error ? { bot_security_error: snap.bot_security_error } : {}),
    };
}

export async function pruneExpiredSecurityRows(
    db: D1DatabaseLike,
    nowSec = Math.floor(Date.now() / 1000),
): Promise<void> {
    const eventCutoff = nowSec - EVENT_RETENTION_SECONDS;
    const incidentCutoff = nowSec - RESOLVED_INCIDENT_RETENTION_SECONDS;
    const originCutoff = nowSec - UNTRUSTED_ORIGIN_RETENTION_SECONDS;
    const stmts: D1PreparedStatementLike[] = [
        db.prepare(`DELETE FROM security_events WHERE occurred_at < ?`).bind(eventCutoff),
        db
            .prepare(
                `DELETE FROM security_incidents
                 WHERE status IN ('resolved', 'false_positive')
                   AND resolved_at IS NOT NULL
                   AND resolved_at < ?`,
            )
            .bind(incidentCutoff),
        db
            .prepare(
                `DELETE FROM security_incidents
                 WHERE status IN ('resolved', 'false_positive')
                   AND resolved_at IS NULL
                   AND last_seen_at < ?`,
            )
            .bind(incidentCutoff),
        db
            .prepare(
                `DELETE FROM security_known_origins
                 WHERE trusted = 0
                   AND last_seen_at < ?`,
            )
            .bind(originCutoff),
    ];
    try {
        if (typeof db.batch === "function") {
            await db.batch(stmts);
        } else {
            for (const stmt of stmts) {
                await stmt.run();
            }
        }
        invalidateSecuritySnapshotCache();
    } catch {
        // Degrade gracefully when security tables are not yet migrated.
    }
}
