CREATE INDEX IF NOT EXISTS `session_expiresAt_idx` ON `session` (`expires_at`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `verification_expiresAt_idx` ON `verification` (`expires_at`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `oauthAccessToken_expiresAt_idx` ON `oauth_access_token` (`expires_at`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `oauthRefreshToken_expiresAt_idx` ON `oauth_refresh_token` (`expires_at`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `oauthClientAssertion_expiresAt_idx` ON `oauth_client_assertion` (`expires_at`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `rateLimit_lastRequest_idx` ON `rate_limit` (`last_request`);
