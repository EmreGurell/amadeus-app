ALTER TABLE `agents` ADD `disabled` integer DEFAULT false NOT NULL;--> statement-breakpoint
ALTER TABLE `agents` ADD `model` text;--> statement-breakpoint
ALTER TABLE `agents` ADD `delegation_max_depth` integer;--> statement-breakpoint
ALTER TABLE `agents` ADD `timeout_seconds` integer;--> statement-breakpoint
ALTER TABLE `agents` ADD `max_turns` integer;