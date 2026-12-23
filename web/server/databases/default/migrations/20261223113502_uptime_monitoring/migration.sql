CREATE TABLE `uptime_hourly` (
	`hour_unix` integer PRIMARY KEY,
	`total_minutes` integer NOT NULL,
	`operational_minutes` integer NOT NULL,
	`degraded_minutes` integer NOT NULL,
	`down_minutes` integer NOT NULL,
	`restart_count` integer DEFAULT 0 NOT NULL,
	`first_minute_unix` integer NOT NULL
);
--> statement-breakpoint
CREATE TABLE `uptime_minutes` (
	`minute_unix` integer PRIMARY KEY,
	`status` text NOT NULL,
	`reason` text,
	`boot_id` text,
	`latency_ms` integer,
	`checked_at` integer NOT NULL
);
--> statement-breakpoint
CREATE TABLE `uptime_monitor_state` (
	`id` integer PRIMARY KEY,
	`last_minute_unix` integer NOT NULL,
	`last_status` text NOT NULL,
	`last_reason` text,
	`last_boot_id` text,
	`last_checked_at` integer NOT NULL,
	`last_latency_ms` integer
);
