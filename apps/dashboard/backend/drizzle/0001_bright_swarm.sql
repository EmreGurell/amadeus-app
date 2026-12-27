CREATE TABLE `tasks` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`prompt` text NOT NULL,
	`requested_agent_id` text,
	`assigned_agent_id` text,
	`status` text DEFAULT 'pending' NOT NULL,
	`account_id` text,
	`output` text,
	`error_message` text,
	`session_id` text NOT NULL,
	`created_at` integer NOT NULL,
	`updated_at` integer NOT NULL,
	`completed_at` integer
);
