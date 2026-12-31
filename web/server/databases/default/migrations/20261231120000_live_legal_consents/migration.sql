CREATE TABLE IF NOT EXISTS `live_legal_consents` (
	`user_id` text PRIMARY KEY NOT NULL,
	`accepted_version` text NOT NULL,
	`accepted_at` integer NOT NULL,
	`updated_at` integer NOT NULL
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `liveLegalConsents_acceptedVersion_idx` ON `live_legal_consents` (`accepted_version`);
