CREATE INDEX IF NOT EXISTS `securityKnownOrigins_trustedLastSeen_idx` ON `security_known_origins` (`trusted` DESC, `last_seen_at` DESC);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `securityIncidents_statusResolvedAt_idx` ON `security_incidents` (`status`, `resolved_at`);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `securityEvents_occurredAtId_idx` ON `security_events` (`occurred_at` DESC, `id` DESC);
