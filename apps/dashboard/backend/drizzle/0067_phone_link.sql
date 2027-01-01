CREATE TABLE `phone_link` (
	`id` integer PRIMARY KEY NOT NULL,
	`server_url` text NOT NULL,
	`host_id` text NOT NULL,
	`server_token` text NOT NULL,
	`created_at` integer NOT NULL
);
--> statement-breakpoint
CREATE TABLE `phone_link_peers` (
	`id` text PRIMARY KEY NOT NULL,
	`device_id` text NOT NULL,
	`psk` text NOT NULL,
	`created_at` integer NOT NULL
);
