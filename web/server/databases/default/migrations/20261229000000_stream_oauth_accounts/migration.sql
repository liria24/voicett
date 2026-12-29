CREATE TABLE IF NOT EXISTS `stream_oauth_accounts` (
	`account_id` text PRIMARY KEY NOT NULL,
	`user_id` text NOT NULL,
	`provider` text NOT NULL,
	`provider_account_id` text NOT NULL,
	`sealed_access_token` text NOT NULL,
	`sealed_refresh_token` text NOT NULL,
	`expires_at` integer NOT NULL,
	`scopes` text DEFAULT '' NOT NULL,
	`token_version` integer DEFAULT 1 NOT NULL,
	`updated_at` integer NOT NULL,
	CONSTRAINT `fk_stream_oauth_accounts_user_id` FOREIGN KEY (`user_id`) REFERENCES `user`(`id`) ON DELETE CASCADE
);
--> statement-breakpoint
CREATE UNIQUE INDEX IF NOT EXISTS `streamOauthAccounts_providerAccount_uidx` ON `stream_oauth_accounts` (`provider`, `provider_account_id`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `streamOauthAccounts_userId_idx` ON `stream_oauth_accounts` (`user_id`);
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS `internal_jwt_replays` (
	`jti` text PRIMARY KEY NOT NULL,
	`expires_at` integer NOT NULL
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `internalJwtReplays_expiresAt_idx` ON `internal_jwt_replays` (`expires_at`);
