ALTER TABLE `rules` ADD `target_model` text;--> statement-breakpoint
ALTER TABLE `rules` ADD `target_account_id` text;--> statement-breakpoint
ALTER TABLE `rules` ADD `target_effort` text;--> statement-breakpoint
ALTER TABLE `rules` ADD `target_fast` integer;--> statement-breakpoint
ALTER TABLE `tasks` ADD `target_brand` text;--> statement-breakpoint
ALTER TABLE `tasks` ADD `model` text;--> statement-breakpoint
ALTER TABLE `tasks` ADD `requested_account_id` text;--> statement-breakpoint
ALTER TABLE `tasks` ADD `effort` text;--> statement-breakpoint
ALTER TABLE `tasks` ADD `fast` integer;