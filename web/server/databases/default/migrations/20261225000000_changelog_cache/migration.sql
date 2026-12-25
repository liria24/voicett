CREATE TABLE IF NOT EXISTS `changelog_cache` (
	`cache_key` text PRIMARY KEY NOT NULL,
	`payload_json` text NOT NULL,
	`fetched_at` integer NOT NULL,
	`expires_at` integer NOT NULL
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `changelogCache_expiresAt_idx` ON `changelog_cache` (`expires_at`);
