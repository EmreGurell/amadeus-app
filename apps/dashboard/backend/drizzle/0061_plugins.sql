CREATE TABLE `plugins` (
	`id` text PRIMARY KEY NOT NULL,
	`name` text NOT NULL,
	`description` text NOT NULL,
	`version` text,
	`source_url` text NOT NULL,
	`source_subdir` text,
	`commit_sha` text,
	`content_digest` text NOT NULL,
	`inventory` text NOT NULL,
	`trust` text NOT NULL,
	`active` integer DEFAULT true NOT NULL,
	`created_at` integer NOT NULL
);
--> statement-breakpoint
ALTER TABLE `skills` ADD `plugin_id` text;