DROP INDEX `tasks_claim_idx`;--> statement-breakpoint
ALTER TABLE `tasks` ADD `target_environment_id` text;--> statement-breakpoint
CREATE INDEX `tasks_claim_idx` ON `tasks` (`status`,`runner`,`target_environment_id`,`created_at`,`id`);