CREATE TABLE IF NOT EXISTS `security_alert_config` (
	`id` integer PRIMARY KEY NOT NULL,
	`sealed_webhook_url` text,
	`webhook_host` text,
	`webhook_id` text,
	`webhook_thread_id` text,
	`alert_min_severity` text,
	`updated_at` integer NOT NULL,
	`updated_by` text
);
--> statement-breakpoint
ALTER TABLE `security_incidents` ADD COLUMN `assignee_id` text;
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `securityIncidents_assigneeId_idx` ON `security_incidents` (`assignee_id`);
--> statement-breakpoint
DROP INDEX IF EXISTS `securityIncidents_activeFingerprint_uidx`;
--> statement-breakpoint
UPDATE `security_incidents` SET `status` = 'open' WHERE `status` = 'acknowledged';
--> statement-breakpoint
UPDATE `security_incidents` SET `status` = 'dismissed' WHERE `status` = 'false_positive';
--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS `securityIncidents_activeFingerprint_uidx` ON `security_incidents` (`fingerprint`) WHERE `status` = 'open';
