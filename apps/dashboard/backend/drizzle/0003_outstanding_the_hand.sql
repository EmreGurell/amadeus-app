CREATE TABLE `agents` (
	`id` text PRIMARY KEY NOT NULL,
	`name` text NOT NULL,
	`persona` text NOT NULL,
	`task` text NOT NULL,
	`brand` text NOT NULL,
	`extra_args` text,
	`gateway_synced` integer DEFAULT false NOT NULL,
	`created_at` integer NOT NULL,
	`updated_at` integer NOT NULL
);
