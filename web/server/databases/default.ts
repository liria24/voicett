import { integer, sqliteTable, text } from "drizzle-orm/sqlite-core";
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
    },
});
