import type {
    AdminSecuritySnapshot,
    SecurityEventSeverity,
    SecurityEventSource,
    SecurityIncidentCategory,
    SecurityIncidentCounts,
    SecurityIncidentSeverity,
    SecurityOriginKind,
} from "../../../shared/types/security";
import type {
    securityAlertConfig,
    securityEvents,
    securityIncidents,
    securityKnownOrigins,
    securityMonitorState,
} from "../../databases/default";
import type { FetchLike } from "../http-client";
import type { RequestNetworkInfo } from "./request";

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

export class SecurityIncidentValidationError extends Error {
    readonly status: number;
    readonly code: string;

    constructor(status: number, code: string, message: string) {
        super(message);
        this.name = "SecurityIncidentValidationError";
        this.status = status;
        this.code = code;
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
    aliasFingerprints?: readonly string[];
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
    recordEventOnRepeat?: boolean;
    alwaysRecordEvent?: boolean;
}

export type SecurityEventDbRow = typeof securityEvents.$inferSelect;
export type SecurityIncidentDbRow = typeof securityIncidents.$inferSelect;
export type SecurityAlertConfigDbRow = typeof securityAlertConfig.$inferSelect;
export type KnownOriginDbRow = typeof securityKnownOrigins.$inferSelect;
export type SecurityMonitorStateDbRow = typeof securityMonitorState.$inferSelect;

export interface SecurityMonitorStateRow {
    baseline_initialized: number;
    last_session_created_at_ms: number;
    last_session_id: string;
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

export interface SecurityIncidentCountsResult {
    timestamp: string;
    counts: SecurityIncidentCounts;
}

export interface CachedSecurityCountsEntry {
    result: SecurityIncidentCountsResult;
    expiresAtMs: number;
}

export const securitySnapshotCache = new Map<string, CachedSecuritySnapshotEntry>();
export const securityCountsCache: { entry: CachedSecurityCountsEntry | null } = {
    entry: null,
};

export function invalidateSecuritySnapshotCache(): void {
    securitySnapshotCache.clear();
    securityCountsCache.entry = null;
}

export function resetSecuritySnapshotCacheForTest(): void {
    securitySnapshotCache.clear();
    securityCountsCache.entry = null;
}
