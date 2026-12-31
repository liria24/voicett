import { sql } from "drizzle-orm";

import {
    SECURITY_EVENT_SEVERITIES,
    SECURITY_INCIDENT_SEVERITIES,
    SECURITY_INCIDENT_STATUS_FILTERS,
    SECURITY_INCIDENT_STATUSES,
} from "../../../shared/constants/domain";
import type {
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
    SecurityOwnerAssignee,
} from "../../../shared/types/security";
import { normalizeEnum } from "../../../shared/utils/text";
import { securityEvents, securityIncidents } from "../../databases/default";
import type { VoicettDatabase } from "../d1";
import { isRecord, readEnvCsv, readEnvString } from "../env";
import type { EnvRecord } from "../env";
import { readAlertMinSeverity, readSecurityWebhookUrl } from "./notifier";
import { sanitizeBoundedText } from "./request";
import type {
    CountRow,
    KnownOriginDbRow,
    SecurityEventDbRow,
    SecurityEventInput,
    SecurityIncidentDbRow,
    SecurityMonitorStateDbRow,
    SecurityMonitorStateRow,
} from "./types";

const MAX_JSON_BYTES = 2048;
const DEFAULT_RAILWAY_MONTHLY_USD_THRESHOLD = 15;
const DEFAULT_RAILWAY_MEMORY_PRESSURE_MIB = 768;

export function toIso(unixSec: number): string {
    return new Date(unixSec * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
}

export function clampString(raw: string | undefined, maxLen: number): string | null {
    return sanitizeBoundedText(raw, maxLen, true) ?? null;
}

export function serializeBoundedJson(data: Record<string, unknown> | undefined): string | null {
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

export function normalizeIncidentSeverity(raw: string): SecurityIncidentSeverity {
    return normalizeEnum(raw, SECURITY_INCIDENT_SEVERITIES, "medium");
}

function normalizeSeverity(raw: string): SecurityEventSeverity {
    return normalizeEnum(raw, SECURITY_EVENT_SEVERITIES, "info");
}

function normalizeStatus(raw: string): SecurityIncidentStatus {
    return normalizeEnum(raw, SECURITY_INCIDENT_STATUSES, "open");
}

export function normalizeSecurityStatusFilter(
    raw: string | undefined,
): SecurityIncidentStatusFilter {
    const trimmed = raw?.trim().toLowerCase();
    if (trimmed === "active") {
        return "open";
    }
    return normalizeEnum(trimmed, SECURITY_INCIDENT_STATUS_FILTERS, "open");
}

export function readRailwayMonthlyThresholdConfig(env: EnvRecord): {
    threshold: number;
    explicit: boolean;
} {
    const raw = readEnvString(env, "SECURITY_RAILWAY_MONTHLY_USD_THRESHOLD");
    if (raw) {
        const parsed = Number(raw);
        if (Number.isFinite(parsed) && parsed > 0) {
            return { threshold: parsed, explicit: true };
        }
    }
    return { threshold: DEFAULT_RAILWAY_MONTHLY_USD_THRESHOLD, explicit: false };
}

export function readRailwayMonthlyThreshold(env: EnvRecord): number {
    return readRailwayMonthlyThresholdConfig(env).threshold;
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
        last_session_id: "",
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

export function normalizeMonitorStateRow(
    row: SecurityMonitorStateDbRow | null | undefined,
    fallback: SecurityMonitorStateRow,
): SecurityMonitorStateRow {
    if (!row) {
        return fallback;
    }
    return {
        baseline_initialized: Number(row.baselineInitialized ?? 0),
        last_session_created_at_ms: Number(row.lastSessionCreatedAtMs ?? 0),
        last_session_id: typeof row.lastSessionId === "string" ? row.lastSessionId : "",
        last_oauth_client_created_at_ms: Number(row.lastOauthClientCreatedAtMs ?? 0),
        last_go_poll_at: Number(row.lastGoPollAt ?? 0),
        last_go_boot_id: row.lastGoBootId ?? null,
        last_go_counters_json: row.lastGoCountersJson ?? null,
        last_infra_check_at: Number(row.lastInfraCheckAt ?? 0),
        last_sc_check_at: Number(row.lastScCheckAt ?? 0),
        last_feedback_scan_id: Number(row.lastFeedbackScanId ?? 0),
        consecutive_down_minutes: Number(row.consecutiveDownMinutes ?? 0),
        consecutive_disconnected_minutes: Number(row.consecutiveDisconnectedMinutes ?? 0),
    };
}

export function emptyIncidentCounts(): SecurityIncidentCounts {
    return {
        open_critical: 0,
        open_high: 0,
        open_medium: 0,
        open_low: 0,
        open_total: 0,
        resolved_total: 0,
        dismissed_total: 0,
    };
}

export function aggregateCounts(rows: readonly CountRow[]): SecurityIncidentCounts {
    const counts = emptyIncidentCounts();
    for (const row of rows) {
        const cnt = Number(row.cnt ?? 0);
        if (row.status === "open") {
            counts.open_total += cnt;
            if (row.severity === "critical") {
                counts.open_critical += cnt;
            } else if (row.severity === "high") {
                counts.open_high += cnt;
            } else if (row.severity === "medium") {
                counts.open_medium += cnt;
            } else if (row.severity === "low") {
                counts.open_low += cnt;
            }
        } else if (row.status === "resolved") {
            counts.resolved_total += cnt;
        } else if (row.status === "dismissed") {
            counts.dismissed_total += cnt;
        }
    }
    return counts;
}

export function mapIncidentRow(
    row: SecurityIncidentDbRow,
    assigneeMap?: ReadonlyMap<string, SecurityOwnerAssignee>,
): SecurityIncidentItem {
    const assignee =
        row.assigneeId && assigneeMap ? (assigneeMap.get(row.assigneeId) ?? null) : null;
    return {
        id: Number(row.id),
        fingerprint: row.fingerprint,
        category: row.category as SecurityIncidentCategory,
        severity: normalizeIncidentSeverity(row.severity),
        status: normalizeStatus(row.status),
        title: row.title,
        description: row.description,
        evidence: parseJsonRecord(row.evidenceJson),
        occurrence_count: Number(row.occurrenceCount ?? 1),
        first_seen_at: toIso(Number(row.firstSeenAt)),
        last_seen_at: toIso(Number(row.lastSeenAt)),
        ...(row.lastNotifiedAt ? { last_notified_at: toIso(Number(row.lastNotifiedAt)) } : {}),
        ...(row.resolvedAt ? { resolved_at: toIso(Number(row.resolvedAt)) } : {}),
        ...(row.resolvedBy ? { resolved_by: row.resolvedBy } : {}),
        ...(row.resolutionNote ? { resolution_note: row.resolutionNote } : {}),
        ...(assignee ? { assignee } : {}),
    };
}

export function mapEventRow(row: SecurityEventDbRow): SecurityEventItem {
    return {
        id: Number(row.id),
        occurred_at: toIso(Number(row.occurredAt)),
        source: row.source as SecurityEventSource,
        event_type: row.eventType,
        severity: normalizeSeverity(row.severity),
        ...(row.actorId ? { actor_id: row.actorId } : {}),
        ...(row.ipAddress ? { ip_address: row.ipAddress } : {}),
        ...(row.country ? { country: row.country } : {}),
        ...(row.asn ? { asn: row.asn } : {}),
        ...(row.userAgent ? { user_agent: row.userAgent } : {}),
        ...(row.path ? { path: row.path } : {}),
        summary: row.summary,
        metadata: parseJsonRecord(row.metadataJson),
        ...(row.incidentId ? { incident_id: Number(row.incidentId) } : {}),
    };
}

export function mapOriginRow(row: KnownOriginDbRow): SecurityKnownOriginItem {
    return {
        kind: row.kind as SecurityOriginKind,
        value: row.value,
        ...(row.label ? { label: row.label } : {}),
        first_seen_at: toIso(Number(row.firstSeenAt)),
        last_seen_at: toIso(Number(row.lastSeenAt)),
        seen_count: Number(row.seenCount ?? 1),
        trusted: Number(row.trusted ?? 0) === 1,
    };
}

export function buildMonitorHealth(
    env: EnvRecord,
    state: SecurityMonitorStateRow,
    alertConfig?: {
        webhookConfigured: boolean;
        alertMinSeverity: SecurityIncidentSeverity;
    },
): SecurityMonitorHealth {
    return {
        webhook_configured: alertConfig
            ? alertConfig.webhookConfigured
            : readSecurityWebhookUrl(env) !== null,
        alert_min_severity: alertConfig ? alertConfig.alertMinSeverity : readAlertMinSeverity(env),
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

export function buildIncidentCountsQuery(db: VoicettDatabase) {
    return db
        .select({
            status: securityIncidents.status,
            severity: securityIncidents.severity,
            cnt: sql<number>`COUNT(*)`.as("cnt"),
        })
        .from(securityIncidents)
        .groupBy(securityIncidents.status, securityIncidents.severity);
}

export function buildInsertEventQuery(db: VoicettDatabase, input: SecurityEventInput) {
    const occurredAt = input.occurredAtSec ?? Math.floor(Date.now() / 1000);
    return db
        .insert(securityEvents)
        .values({
            occurredAt,
            source: input.source,
            eventType: clampString(input.eventType, 64) ?? "unknown",
            severity: input.severity,
            actorId: clampString(input.actorId, 96),
            ipAddress: clampString(input.ipAddress, 64),
            country: clampString(input.country, 8),
            asn: clampString(input.asn, 80),
            userAgent: clampString(input.userAgent, 200),
            path: clampString(input.path, 160),
            summary: clampString(input.summary, 300) ?? "Security event",
            metadataJson: serializeBoundedJson(input.metadata),
            incidentId: input.incidentId ?? null,
        })
        .returning({
            id: securityEvents.id,
            summary: securityEvents.summary,
            source: securityEvents.source,
            eventType: securityEvents.eventType,
            path: securityEvents.path,
        });
}
