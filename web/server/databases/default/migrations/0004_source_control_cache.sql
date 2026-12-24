CREATE TABLE IF NOT EXISTS `source_control_cache` (
	`cache_key` text PRIMARY KEY NOT NULL,
	`payload_json` text NOT NULL,
	`fetched_at` integer NOT NULL,
	`expires_at` integer NOT NULL
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `sourceControlCache_expiresAt_idx` ON `source_control_cache` (`expires_at`);
