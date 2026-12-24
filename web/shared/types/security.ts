export type SecurityEventSeverity = "info" | "low" | "medium" | "high" | "critical";

export type SecurityIncidentSeverity = "low" | "medium" | "high" | "critical";

export type SecurityEventSource =
    | "web_edge"
    | "auth"
    | "mcp"
    | "admin_api"
    | "bot"
    | "infra"
    | "supply_chain";

export type SecurityIncidentCategory =
    | "unauthorized_access"
    | "account_takeover"
    | "mcp_abuse"
    | "bot_abuse"
    | "prompt_injection"
    | "infra_anomaly"
    | "supply_chain";

export type SecurityIncidentStatus = "open" | "acknowledged" | "resolved" | "false_positive";

export type SecurityIncidentStatusFilter = SecurityIncidentStatus | "active" | "all";

export type SecurityOriginKind =
    | "owner_ip"
    | "owner_country"
    | "owner_asn"
    | "owner_ua"
    | "oauth_client";

export type PromptInjectionRiskLevel = "none" | "low" | "medium" | "high";

export interface PromptInjectionAssessment {
    risk_level: PromptInjectionRiskLevel;
    score: number;
    signals: string[];
}

export interface GoSecurityCounters {
    dm_rejected: number;
    permission_denied: number;
    feedback_cooldown_hits: number;
    dict_invalid_regex: number;
    dict_mutations: number;
    guild_joins: number;
    guild_leaves: number;
    tts_enqueue_errors: number;
    http_auth_failures: number;
    http_static_bearer_uses: number;
    http_not_found_probes: number;
}

export interface GoSecurityRecentEvent {
    timestamp: string;
    kind: string;
    target?: string;
    actor?: string;
    detail?: string;
}

export interface GoAdminSecurityResponse {
    timestamp: string;
    boot_id?: string;
    started_at: string;
    latest_feedback_id?: number;
    counters: GoSecurityCounters;
    recent_events: GoSecurityRecentEvent[];
}

export interface SecurityEventItem {
    id: number;
    occurred_at: string;
    source: SecurityEventSource;
    event_type: string;
    severity: SecurityEventSeverity;
    actor_id?: string;
    ip_address?: string;
    country?: string;
    asn?: string;
    user_agent?: string;
    path?: string;
    summary: string;
    metadata?: Record<string, unknown>;
    incident_id?: number;
}

export interface SecurityIncidentItem {
    id: number;
    fingerprint: string;
    category: SecurityIncidentCategory;
    severity: SecurityIncidentSeverity;
    status: SecurityIncidentStatus;
    title: string;
    description: string;
    evidence?: Record<string, unknown>;
    occurrence_count: number;
    first_seen_at: string;
    last_seen_at: string;
    last_notified_at?: string;
    resolved_at?: string;
    resolved_by?: string;
    resolution_note?: string;
}

export interface SecurityKnownOriginItem {
    kind: SecurityOriginKind;
    value: string;
    label?: string;
    first_seen_at: string;
    last_seen_at: string;
    seen_count: number;
    trusted: boolean;
}

export interface SecurityIncidentCounts {
    open_critical: number;
    open_high: number;
    open_medium: number;
    open_low: number;
    open_total: number;
    acknowledged_total: number;
    resolved_total: number;
    false_positive_total: number;
}

export interface SecurityMonitorHealth {
    webhook_configured: boolean;
    alert_min_severity: SecurityIncidentSeverity;
    baseline_initialized: boolean;
    allowed_countries: string[];
    railway_monthly_usd_threshold: number;
    last_go_poll_at?: string;
    last_infra_check_at?: string;
    last_sc_check_at?: string;
}

export interface AdminSecuritySnapshot {
    timestamp: string;
    status_filter: SecurityIncidentStatusFilter;
    counts: SecurityIncidentCounts;
    events_24h: number;
    monitor: SecurityMonitorHealth;
    incidents: SecurityIncidentItem[];
    recent_events: SecurityEventItem[];
    known_origins: SecurityKnownOriginItem[];
    bot_security: GoAdminSecurityResponse | null;
    bot_security_error?: string;
}

export interface AdminSecuritySummaryResponse {
    timestamp: string;
    counts: SecurityIncidentCounts;
    events_24h: number;
    monitor: SecurityMonitorHealth;
    top_open_incidents: SecurityIncidentItem[];
    bot_security: GoAdminSecurityResponse | null;
    bot_security_error?: string;
}

export interface AdminSecurityIncidentUpdateResponse {
    timestamp: string;
    incident: SecurityIncidentItem;
    counts: SecurityIncidentCounts;
}
