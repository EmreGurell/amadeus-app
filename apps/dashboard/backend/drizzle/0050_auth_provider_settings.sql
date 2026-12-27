CREATE TABLE `auth_provider_settings` (
	`provider` text PRIMARY KEY NOT NULL,
	`client_id` text NOT NULL,
	`updated_at` integer NOT NULL
);
