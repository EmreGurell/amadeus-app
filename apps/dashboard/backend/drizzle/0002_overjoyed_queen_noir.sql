ALTER TABLE `tasks` ADD `mode` text DEFAULT 'single' NOT NULL;--> statement-breakpoint
ALTER TABLE `tasks` ADD `project_id` integer;--> statement-breakpoint
ALTER TABLE `tasks` ADD `ceo_agent_id` text;--> statement-breakpoint
ALTER TABLE `tasks` ADD `coder_agent_id` text;--> statement-breakpoint
ALTER TABLE `tasks` ADD `qa_agent_id` text;--> statement-breakpoint
ALTER TABLE `tasks` ADD `worktree_path` text;--> statement-breakpoint
ALTER TABLE `tasks` ADD `continue_of_task_id` integer;