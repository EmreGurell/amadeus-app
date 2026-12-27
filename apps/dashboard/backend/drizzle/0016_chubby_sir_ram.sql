ALTER TABLE `rules` ADD `runner` text DEFAULT 'desktop' NOT NULL;--> statement-breakpoint
ALTER TABLE `rules` ADD `pre_approved` text DEFAULT '[]' NOT NULL;--> statement-breakpoint
ALTER TABLE `tasks` ADD `runner` text DEFAULT 'desktop' NOT NULL;--> statement-breakpoint
ALTER TABLE `tasks` ADD `pre_approved` text DEFAULT '[]' NOT NULL;--> statement-breakpoint
ALTER TABLE `tasks` ADD `runner_id` text;--> statement-breakpoint
ALTER TABLE `tasks` ADD `runner_label` text;--> statement-breakpoint
ALTER TABLE `tasks` ADD `claimed_at` integer;--> statement-breakpoint
ALTER TABLE `tasks` ADD `lease_expires_at` integer;--> statement-breakpoint
ALTER TABLE `tasks` ADD `attempts` integer DEFAULT 0 NOT NULL;--> statement-breakpoint
CREATE INDEX `tasks_claim_idx` ON `tasks` (`status`,`runner`,`created_at`,`id`);