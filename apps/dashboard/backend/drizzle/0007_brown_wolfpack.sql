CREATE TABLE `chat_sessions` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`agent_id` text,
	`brand` text NOT NULL,
	`project_id` integer,
	`adhoc_workdir` text,
	`cli_session_id` text NOT NULL,
	`title` text NOT NULL,
	`created_at` integer NOT NULL
);
