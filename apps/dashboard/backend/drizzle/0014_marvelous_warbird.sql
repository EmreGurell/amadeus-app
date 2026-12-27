CREATE TABLE `rule_runs` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`rule_id` integer NOT NULL,
	`fired_at` integer NOT NULL,
	`origin` text NOT NULL,
	`event_name` text,
	`task_id` integer,
	`outcome` text NOT NULL,
	`detail` text,
	`idempotency_key` text
);
--> statement-breakpoint
CREATE INDEX `rule_runs_history_idx` ON `rule_runs` (`rule_id`,`fired_at`,`id`);--> statement-breakpoint
CREATE UNIQUE INDEX `rule_runs_idempotency_idx` ON `rule_runs` (`rule_id`,`idempotency_key`);--> statement-breakpoint
CREATE TABLE `rules` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`name` text NOT NULL,
	`enabled` integer DEFAULT true NOT NULL,
	`trigger_kind` text NOT NULL,
	`trigger_config` text NOT NULL,
	`prompt` text NOT NULL,
	`requested_agent_id` text,
	`mode` text DEFAULT 'single' NOT NULL,
	`project_id` integer,
	`ceo_agent_id` text,
	`coder_agent_id` text,
	`qa_agent_id` text,
	`timezone` text NOT NULL,
	`created_at` integer NOT NULL,
	`updated_at` integer NOT NULL,
	`last_run_at` integer,
	`next_run_at` integer
);
--> statement-breakpoint
CREATE INDEX `rules_due_idx` ON `rules` (`enabled`,`next_run_at`);--> statement-breakpoint
CREATE INDEX `rules_event_idx` ON `rules` (`trigger_kind`);