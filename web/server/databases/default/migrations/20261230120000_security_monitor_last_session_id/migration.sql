ALTER TABLE `security_monitor_state` ADD COLUMN `last_session_id` text DEFAULT '' NOT NULL;
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `session_createdAt_id_idx` ON `session` (`created_at`, `id`);
