import type {
    AdminSecuritySnapshot,
    SecurityEventSeverity,
    SecurityEventSource,
    SecurityIncidentCategory,
    SecurityIncidentSeverity,
    SecurityOriginKind,
} from "../../../shared/types/security";
import type { FetchLike } from "../voicett/transport";
import type { RequestNetworkInfo } from "../security-request";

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

export interface SecurityEventDbRow {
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

export interface SecurityIncidentDbRow {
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

export interface KnownOriginDbRow {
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

export interface CountRow {
    status: string;
    severity: string;
    cnt: number;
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

export interface CachedSecuritySnapshotEntry {
    snapshot: AdminSecuritySnapshot;
    expiresAtMs: number;
}

export const securitySnapshotCache = new Map<string, CachedSecuritySnapshotEntry>();

export function invalidateSecuritySnapshotCache(): void {
    securitySnapshotCache.clear();
}

export function resetSecuritySnapshotCacheForTest(): void {
    securitySnapshotCache.clear();
}
