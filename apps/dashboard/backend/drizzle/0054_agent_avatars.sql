CREATE TABLE `agent_avatars` (
	`agent_id` text PRIMARY KEY NOT NULL,
	`image` blob NOT NULL,
	`rev` text NOT NULL,
	`source_system` text,
	`source_json` text,
	`updated_at` text NOT NULL
);
