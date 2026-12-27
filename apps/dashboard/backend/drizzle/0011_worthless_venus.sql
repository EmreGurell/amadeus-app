ALTER TABLE `agents` ADD `account_id` text;--> statement-breakpoint
ALTER TABLE `agents` ADD `allow_local_fallback` integer DEFAULT false NOT NULL;--> statement-breakpoint
ALTER TABLE `agents` ADD `allow_mem0_learning` integer DEFAULT false NOT NULL;