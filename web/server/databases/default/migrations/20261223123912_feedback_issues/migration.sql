CREATE TABLE `feedback_issues` (
	`feedback_id` integer PRIMARY KEY,
	`repo` text NOT NULL,
	`issue_number` integer NOT NULL,
	`issue_url` text NOT NULL,
	`issue_title` text NOT NULL,
	`created_at` integer NOT NULL
);
