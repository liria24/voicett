CREATE INDEX IF NOT EXISTS `securityIncidents_statusFingerprint_idx` ON `security_incidents` (`status`, `fingerprint`, `resolved_at` DESC, `id` DESC);
