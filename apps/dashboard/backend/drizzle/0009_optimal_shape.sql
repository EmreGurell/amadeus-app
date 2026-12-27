CREATE TABLE `chat_messages` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`chat_session_id` integer NOT NULL,
	`seq` integer NOT NULL,
	`kind` text NOT NULL,
	`text` text,
	`tool` text,
	`input` text,
	`output` text,
	`is_error` integer,
	`cost_usd` real,
	`input_tokens` integer,
	`output_tokens` integer
);
