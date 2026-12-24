import { integer, primaryKey, sqliteTable, text } from "drizzle-orm/sqlite-core";
import { defineDatabase } from "vite-hub/database";

export const uptimeMinutes = sqliteTable("uptime_minutes", {
    minuteUnix: integer("minute_unix").primaryKey(),
    status: text("status").notNull(),
    reason: text("reason"),
    bootId: text("boot_id"),
    latencyMs: integer("latency_ms"),
    checkedAt: integer("checked_at").notNull(),
});

export const uptimeHourly = sqliteTable("uptime_hourly", {
    hourUnix: integer("hour_unix").primaryKey(),
    totalMinutes: integer("total_minutes").notNull(),
    operationalMinutes: integer("operational_minutes").notNull(),
    degradedMinutes: integer("degraded_minutes").notNull(),
    downMinutes: integer("down_minutes").notNull(),
    restartCount: integer("restart_count").notNull().default(0),
    firstMinuteUnix: integer("first_minute_unix").notNull(),
});

export const uptimeMonitorState = sqliteTable("uptime_monitor_state", {
    id: integer("id").primaryKey(),
    lastMinuteUnix: integer("last_minute_unix").notNull(),
    lastStatus: text("last_status").notNull(),
    lastReason: text("last_reason"),
    lastBootId: text("last_boot_id"),
    lastCheckedAt: integer("last_checked_at").notNull(),
    lastLatencyMs: integer("last_latency_ms"),
});

export const feedbackIssues = sqliteTable("feedback_issues", {
    feedbackId: integer("feedback_id").primaryKey(),
    repo: text("repo").notNull(),
    issueNumber: integer("issue_number").notNull(),
    issueUrl: text("issue_url").notNull(),
    issueTitle: text("issue_title").notNull(),
    createdAt: integer("created_at").notNull(),
});

export const sourceControlCache = sqliteTable("source_control_cache", {
    cacheKey: text("cache_key").primaryKey(),
    payloadJson: text("payload_json").notNull(),
    fetchedAt: integer("fetched_at").notNull(),
    expiresAt: integer("expires_at").notNull(),
});

export const securityEvents = sqliteTable("security_events", {
    id: integer("id").primaryKey({ autoIncrement: true }),
    occurredAt: integer("occurred_at").notNull(),
    source: text("source").notNull(),
    eventType: text("event_type").notNull(),
    severity: text("severity").notNull(),
    actorId: text("actor_id"),
    ipAddress: text("ip_address"),
    country: text("country"),
    asn: text("asn"),
    userAgent: text("user_agent"),
    path: text("path"),
    summary: text("summary").notNull(),
    metadataJson: text("metadata_json"),
    incidentId: integer("incident_id"),
});

export const securityIncidents = sqliteTable("security_incidents", {
    id: integer("id").primaryKey({ autoIncrement: true }),
    fingerprint: text("fingerprint").notNull(),
    category: text("category").notNull(),
    severity: text("severity").notNull(),
    status: text("status").notNull().default("open"),
    title: text("title").notNull(),
    description: text("description").notNull(),
    evidenceJson: text("evidence_json"),
    occurrenceCount: integer("occurrence_count").notNull().default(1),
    firstSeenAt: integer("first_seen_at").notNull(),
    lastSeenAt: integer("last_seen_at").notNull(),
    lastNotifiedAt: integer("last_notified_at"),
    resolvedAt: integer("resolved_at"),
    resolvedBy: text("resolved_by"),
    resolutionNote: text("resolution_note"),
});

export const securityKnownOrigins = sqliteTable(
    "security_known_origins",
    {
        kind: text("kind").notNull(),
        value: text("value").notNull(),
        label: text("label"),
        firstSeenAt: integer("first_seen_at").notNull(),
        lastSeenAt: integer("last_seen_at").notNull(),
        seenCount: integer("seen_count").notNull().default(1),
        trusted: integer("trusted").notNull().default(0),
    },
    (table) => [primaryKey({ columns: [table.kind, table.value] })],
);

export const securityMonitorState = sqliteTable("security_monitor_state", {
    id: integer("id").primaryKey(),
    baselineInitialized: integer("baseline_initialized").notNull().default(0),
    lastSessionCreatedAtMs: integer("last_session_created_at_ms").notNull().default(0),
    lastOauthClientCreatedAtMs: integer("last_oauth_client_created_at_ms").notNull().default(0),
    lastGoPollAt: integer("last_go_poll_at").notNull().default(0),
    lastGoBootId: text("last_go_boot_id"),
    lastGoCountersJson: text("last_go_counters_json"),
    lastInfraCheckAt: integer("last_infra_check_at").notNull().default(0),
    lastScCheckAt: integer("last_sc_check_at").notNull().default(0),
    lastFeedbackScanId: integer("last_feedback_scan_id").notNull().default(0),
    consecutiveDownMinutes: integer("consecutive_down_minutes").notNull().default(0),
    consecutiveDisconnectedMinutes: integer("consecutive_disconnected_minutes").notNull().default(0),
});

export default defineDatabase({
    cloudflare: {
        binding: "DB",
        databaseId: "047f929a-6fcd-4897-b4f6-f5f46e00fbaf",
        databaseName: "voicett-web",
    },
    schema: {
        uptimeMinutes,
        uptimeHourly,
        uptimeMonitorState,
        feedbackIssues,
        sourceControlCache,
        securityEvents,
        securityIncidents,
        securityKnownOrigins,
        securityMonitorState,
    },
});
