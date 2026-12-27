CREATE TABLE `accounts` (
	`id` text PRIMARY KEY NOT NULL,
	`brand` text NOT NULL,
	`config_env` text,
	`config_path` text,
	`command` text NOT NULL,
	`active` integer DEFAULT true NOT NULL,
	`model` text,
	`local` integer DEFAULT false NOT NULL,
	`gateway_synced` integer DEFAULT false NOT NULL,
	`created_at` integer NOT NULL,
	`updated_at` integer NOT NULL
);
