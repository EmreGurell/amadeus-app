ALTER TABLE `agents` ADD `agent_type` text;--> statement-breakpoint
ALTER TABLE `agents` ADD `filesystem_access` text;--> statement-breakpoint
ALTER TABLE `agents` ADD `workspace_mode` text;--> statement-breakpoint
ALTER TABLE `agents` ADD `delegation_enabled` integer DEFAULT false NOT NULL;--> statement-breakpoint
ALTER TABLE `agents` ADD `delegation_allowed_agents` text;--> statement-breakpoint
ALTER TABLE `agents` ADD `memory_read_scopes` text;--> statement-breakpoint
ALTER TABLE `agents` ADD `memory_write_policy` text;--> statement-breakpoint
ALTER TABLE `agents` ADD `secret_ids` text;