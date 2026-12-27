CREATE TABLE `plugin_marketplaces` (
	`id` text PRIMARY KEY NOT NULL,
	`name` text NOT NULL,
	`source_url` text NOT NULL,
	`source_ref` text,
	`source_subdir` text,
	`commit_sha` text,
	`entries` text NOT NULL,
	`created_at` integer NOT NULL,
	`refreshed_at` integer NOT NULL
);
--> statement-breakpoint
ALTER TABLE `plugins` ADD `marketplace_plugin` text;--> statement-breakpoint
ALTER TABLE `plugins` ADD `selection` text;