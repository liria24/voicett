CREATE TABLE IF NOT EXISTS `security_events` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`occurred_at` integer NOT NULL,
	`source` text NOT NULL,
	`event_type` text NOT NULL,
	`severity` text NOT NULL,
	`actor_id` text,
	`ip_address` text,
	`country` text,
	`asn` text,
	`user_agent` text,
	`path` text,
	`summary` text NOT NULL,
	`metadata_json` text,
	`incident_id` integer
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `securityEvents_occurredAt_idx` ON `security_events` (`occurred_at` DESC);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `securityEvents_typeOccurred_idx` ON `security_events` (`event_type`, `occurred_at` DESC);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `securityEvents_incidentId_idx` ON `security_events` (`incident_id`);
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS `security_incidents` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`fingerprint` text NOT NULL,
	`category` text NOT NULL,
	`severity` text NOT NULL,
	`status` text DEFAULT 'open' NOT NULL,
	`title` text NOT NULL,
	`description` text NOT NULL,
	`evidence_json` text,
	`occurrence_count` integer DEFAULT 1 NOT NULL,
	`first_seen_at` integer NOT NULL,
	`last_seen_at` integer NOT NULL,
	`last_notified_at` integer,
	`resolved_at` integer,
	`resolved_by` text,
	`resolution_note` text
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `securityIncidents_statusLastSeen_idx` ON `security_incidents` (`status`, `last_seen_at` DESC);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `securityIncidents_lastSeen_idx` ON `security_incidents` (`last_seen_at` DESC);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `securityIncidents_statusSeverity_idx` ON `security_incidents` (`status`, `severity`);
--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS `securityIncidents_activeFingerprint_uidx` ON `security_incidents` (`fingerprint`) WHERE `status` IN ('open', 'acknowledged');
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS `security_known_origins` (
	`kind` text NOT NULL,
	`value` text NOT NULL,
	`label` text,
	`first_seen_at` integer NOT NULL,
	`last_seen_at` integer NOT NULL,
	`seen_count` integer DEFAULT 1 NOT NULL,
	`trusted` integer DEFAULT 0 NOT NULL,
	PRIMARY KEY (`kind`, `value`)
);
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS `security_monitor_state` (
	`id` integer PRIMARY KEY NOT NULL,
	`baseline_initialized` integer DEFAULT 0 NOT NULL,
	`last_session_created_at_ms` integer DEFAULT 0 NOT NULL,
	`last_oauth_client_created_at_ms` integer DEFAULT 0 NOT NULL,
	`last_go_poll_at` integer DEFAULT 0 NOT NULL,
	`last_go_boot_id` text,
	`last_go_counters_json` text,
	`last_infra_check_at` integer DEFAULT 0 NOT NULL,
	`last_sc_check_at` integer DEFAULT 0 NOT NULL,
	`last_feedback_scan_id` integer DEFAULT 0 NOT NULL,
	`consecutive_down_minutes` integer DEFAULT 0 NOT NULL,
	`consecutive_disconnected_minutes` integer DEFAULT 0 NOT NULL
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `session_createdAt_idx` ON `session` (`created_at`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `oauthClient_createdAt_idx` ON `oauth_client` (`created_at`);
