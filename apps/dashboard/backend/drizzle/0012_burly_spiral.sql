ALTER TABLE `accounts` ADD `auth` text DEFAULT 'subscription-cli' NOT NULL;--> statement-breakpoint
ALTER TABLE `accounts` ADD `secret_ref` text;--> statement-breakpoint
ALTER TABLE `accounts` ADD `base_url` text;