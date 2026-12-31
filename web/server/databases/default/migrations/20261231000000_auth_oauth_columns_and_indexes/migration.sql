ALTER TABLE `oauth_client` ADD COLUMN `id_token_signed_response_alg` text;
--> statement-breakpoint
ALTER TABLE `oauth_client` ADD COLUMN `sector_identifier` text;
--> statement-breakpoint
ALTER TABLE `oauth_client` ADD COLUMN `expires_at` integer;
--> statement-breakpoint
ALTER TABLE `oauth_client` ADD COLUMN `frontchannel_logout_uri` text;
--> statement-breakpoint
ALTER TABLE `oauth_client` ADD COLUMN `frontchannel_logout_session_required` integer;
--> statement-breakpoint
ALTER TABLE `oauth_client` ADD COLUMN `require_pushed_authorization_requests` integer DEFAULT false;
--> statement-breakpoint
ALTER TABLE `oauth_resource` ADD COLUMN `access_token_format` text;
--> statement-breakpoint
ALTER TABLE `oauth_refresh_token` ADD COLUMN `grant_id` text;
--> statement-breakpoint
ALTER TABLE `oauth_refresh_token` ADD COLUMN `acr` text;
--> statement-breakpoint
ALTER TABLE `oauth_refresh_token` ADD COLUMN `amr` text;
--> statement-breakpoint
ALTER TABLE `oauth_access_token` ADD COLUMN `grant_id` text;
--> statement-breakpoint
ALTER TABLE `oauth_access_token` ADD COLUMN `act` text;
--> statement-breakpoint
ALTER TABLE `oauth_access_token` ADD COLUMN `access_token_claims` text;
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `user_createdAt_idx` ON `user` (`created_at`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `session_active_organization_idx` ON `session` (`active_organization_id`) WHERE `active_organization_id` IS NOT NULL;
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `account_provider_account_idx` ON `account` (`provider_id`, `account_id`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `oauthAccessToken_grantId_idx` ON `oauth_access_token` (`grant_id`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `oauthConsent_userId_clientId_idx` ON `oauth_consent` (`user_id`, `client_id`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `member_userId_organizationId_idx` ON `member` (`user_id`, `organization_id`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `invitation_inviterId_idx` ON `invitation` (`inviter_id`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `invitation_email_status_idx` ON `invitation` (`email`, `status`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `invitation_lower_email_status_expires_idx` ON `invitation` (lower(`email`), `status`, `expires_at`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `invitation_org_status_expires_idx` ON `invitation` (`organization_id`, `status`, `expires_at`);
