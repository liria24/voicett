import { desc, sql } from "drizzle-orm";
import {
    index,
    integer,
    primaryKey,
    sqliteTable,
    text,
    uniqueIndex,
} from "drizzle-orm/sqlite-core";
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

export const sourceControlCache = sqliteTable(
    "source_control_cache",
    {
        cacheKey: text("cache_key").primaryKey(),
        payloadJson: text("payload_json").notNull(),
        fetchedAt: integer("fetched_at").notNull(),
        expiresAt: integer("expires_at").notNull(),
    },
    (table) => [index("sourceControlCache_expiresAt_idx").on(table.expiresAt)],
);

export const changelogCache = sqliteTable(
    "changelog_cache",
    {
        cacheKey: text("cache_key").primaryKey(),
        payloadJson: text("payload_json").notNull(),
        fetchedAt: integer("fetched_at").notNull(),
        expiresAt: integer("expires_at").notNull(),
    },
    (table) => [index("changelogCache_expiresAt_idx").on(table.expiresAt)],
);

export const securityEvents = sqliteTable(
    "security_events",
    {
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
    },
    (table) => [
        index("securityEvents_occurredAt_idx").on(desc(table.occurredAt)),
        index("securityEvents_occurredAtId_idx").on(desc(table.occurredAt), desc(table.id)),
        index("securityEvents_typeOccurred_idx").on(table.eventType, desc(table.occurredAt)),
        index("securityEvents_incidentId_idx").on(table.incidentId),
    ],
);

export const securityIncidents = sqliteTable(
    "security_incidents",
    {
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
        assigneeId: text("assignee_id"),
    },
    (table) => [
        index("securityIncidents_statusLastSeen_idx").on(table.status, desc(table.lastSeenAt)),
        index("securityIncidents_statusResolvedAt_idx").on(table.status, table.resolvedAt),
        index("securityIncidents_lastSeen_idx").on(desc(table.lastSeenAt)),
        index("securityIncidents_statusSeverity_idx").on(table.status, table.severity),
        index("securityIncidents_assigneeId_idx").on(table.assigneeId),
        uniqueIndex("securityIncidents_activeFingerprint_uidx")
            .on(table.fingerprint)
            .where(sql`${table.status} = 'open'`),
        index("securityIncidents_statusFingerprint_idx").on(
            table.status,
            table.fingerprint,
            desc(table.resolvedAt),
            desc(table.id),
        ),
    ],
);

export const securityAlertConfig = sqliteTable("security_alert_config", {
    id: integer("id").primaryKey(),
    sealedWebhookUrl: text("sealed_webhook_url"),
    webhookHost: text("webhook_host"),
    webhookId: text("webhook_id"),
    webhookThreadId: text("webhook_thread_id"),
    alertMinSeverity: text("alert_min_severity"),
    updatedAt: integer("updated_at").notNull(),
    updatedBy: text("updated_by"),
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
    (table) => [
        primaryKey({ columns: [table.kind, table.value] }),
        index("securityKnownOrigins_trustedLastSeen_idx").on(
            desc(table.trusted),
            desc(table.lastSeenAt),
        ),
    ],
);

export const securityMonitorState = sqliteTable("security_monitor_state", {
    id: integer("id").primaryKey(),
    baselineInitialized: integer("baseline_initialized").notNull().default(0),
    lastSessionCreatedAtMs: integer("last_session_created_at_ms").notNull().default(0),
    lastSessionId: text("last_session_id").notNull().default(""),
    lastOauthClientCreatedAtMs: integer("last_oauth_client_created_at_ms").notNull().default(0),
    lastGoPollAt: integer("last_go_poll_at").notNull().default(0),
    lastGoBootId: text("last_go_boot_id"),
    lastGoCountersJson: text("last_go_counters_json"),
    lastInfraCheckAt: integer("last_infra_check_at").notNull().default(0),
    lastScCheckAt: integer("last_sc_check_at").notNull().default(0),
    lastFeedbackScanId: integer("last_feedback_scan_id").notNull().default(0),
    consecutiveDownMinutes: integer("consecutive_down_minutes").notNull().default(0),
    consecutiveDisconnectedMinutes: integer("consecutive_disconnected_minutes")
        .notNull()
        .default(0),
});

export const streamOauthAccounts = sqliteTable(
    "stream_oauth_accounts",
    {
        accountId: text("account_id").primaryKey(),
        userId: text("user_id").notNull(),
        provider: text("provider").notNull(),
        providerAccountId: text("provider_account_id").notNull(),
        sealedAccessToken: text("sealed_access_token").notNull(),
        sealedRefreshToken: text("sealed_refresh_token").notNull(),
        expiresAt: integer("expires_at").notNull(),
        scopes: text("scopes").notNull().default(""),
        tokenVersion: integer("token_version").notNull().default(1),
        updatedAt: integer("updated_at").notNull(),
    },
    (table) => [
        uniqueIndex("streamOauthAccounts_providerAccount_uidx").on(
            table.provider,
            table.providerAccountId,
        ),
        index("streamOauthAccounts_userId_idx").on(table.userId),
    ],
);

export const internalJwtReplays = sqliteTable(
    "internal_jwt_replays",
    {
        jti: text("jti").primaryKey(),
        expiresAt: integer("expires_at").notNull(),
    },
    (table) => [index("internalJwtReplays_expiresAt_idx").on(table.expiresAt)],
);

export const liveLegalConsents = sqliteTable(
    "live_legal_consents",
    {
        userId: text("user_id").primaryKey(),
        acceptedVersion: text("accepted_version").notNull(),
        acceptedAt: integer("accepted_at").notNull(),
        updatedAt: integer("updated_at").notNull(),
    },
    (table) => [index("liveLegalConsents_acceptedVersion_idx").on(table.acceptedVersion)],
);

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
        changelogCache,
        securityEvents,
        securityIncidents,
        securityAlertConfig,
        securityKnownOrigins,
        securityMonitorState,
        streamOauthAccounts,
        internalJwtReplays,
        liveLegalConsents,
    },
});
